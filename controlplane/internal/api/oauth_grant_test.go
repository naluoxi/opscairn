package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

const monitorAll = `"scopes":["monitor"],"all_resources":true,"host_ids":[],"database_ids":[]`
const monitorOne = `"scopes":["monitor"],"all_resources":false,"host_ids":["101"],"database_ids":[]`

func permissionEdit(previous, next string) string {
	return `{"previous":{` + previous + `},` + next + `}`
}

func expiryEdit(previous, next time.Time) string {
	return fmt.Sprintf(`{"previous_expires_at":%q,"expires_at":%q}`, previous.Format(time.RFC3339Nano), next.Format(time.RFC3339Nano))
}

func TestMCPOAuthGrantPermissions(t *testing.T) {
	f := newMCPFixture(t)
	db := f.addDatabase(t, "grant-selected")
	otherDB := f.addDatabase(t, "grant-other")
	const all = `"scopes":["monitor","shell","database.read"],"all_resources":true,"host_ids":[],"database_ids":[]`
	handle, params := f.authorize(t)
	approved := f.decide(t, handle, `"allow":true,"note":"office-fixture",`+all+`,`+expiryField(7), f.adminLogin, 200)
	params.Set("code", approved.Get("code"))
	token := f.exchangeScope(t, params, "monitor shell database.read")
	g, err := f.service.Validate(t.Context(), token.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	assets, work := f.invoke(t, token.AccessToken, "asset_list", map[string]any{})
	if !bytes.Contains(assets, []byte("fixture-b")) {
		t.Fatal("initial grant missing second host")
	}
	args := map[string]any{"work_id": work, "host_id": "101"}
	f.invoke(t, token.AccessToken, "asset_list_execution_targets", args)

	path := fmt.Sprintf("/api/oauth/grants/%d/permissions", g.ID)
	edit := func(previous, next string, status int) {
		t.Helper()
		w := f.send(t, "PUT", path, permissionEdit(previous, next), f.adminLogin, status)
		if status != 200 {
			return
		}
		var updated oauth.AuthorizedApp
		if json.Unmarshal(w.Body.Bytes(), &updated) != nil || !updated.Issued || updated.ID != g.ID || updated.Note != "office-fixture" ||
			!updated.ExpiresAt.Equal(g.ExpiresAt) {
			t.Fatal("wrong app after editing permissions")
		}
	}
	const selected = `"scopes":["monitor","database.read"],"all_resources":false,"host_ids":[%q],"database_ids":[%q]`
	subset := fmt.Sprintf(selected, "101", db)
	replacement := fmt.Sprintf(selected, "102", otherDB)
	edit(all, subset, 200)
	edit(subset, strings.Replace(subset, `"monitor","database.read"`, `"database.read","monitor"`, 1), 200)
	edit(all, monitorOne, 409) // Stale tab, even though this would narrow further.
	edit(subset, fmt.Sprintf(selected, "103", db), 403)
	edit(subset, fmt.Sprintf(selected, "101", "999"), 403)
	edit(subset, strings.Replace(subset, "monitor", "unknown", 1), 400)
	edit(subset, strings.Replace(subset, "monitor", "files.write", 1), 400)
	edit(subset, strings.Replace(subset, `"monitor","database.read"`, "", 1), 400)
	edit(subset, strings.TrimSuffix(monitorOne, `,"database_ids":[]`), 400)

	// Both the old bearer and its work handle must observe the new limits.
	workArgs := map[string]any{"work_id": work}
	assets, _ = f.invoke(t, token.AccessToken, "asset_list", workArgs)
	databases, _ := f.invoke(t, token.AccessToken, "database_list", workArgs)
	if !bytes.Contains(assets, []byte("fixture-a")) || bytes.Contains(assets, []byte("fixture-b")) ||
		!bytes.Contains(databases, []byte("grant-selected")) || bytes.Contains(databases, []byte("grant-other")) {
		t.Fatal("work retained stale resource access")
	}
	f.reject(t, token.AccessToken, "asset_list_execution_targets", args)

	// Changing IDs without changing their counts is a real permission edit.
	edit(subset, replacement, 200)
	assets, _ = f.invoke(t, token.AccessToken, "asset_list", workArgs)
	databases, _ = f.invoke(t, token.AccessToken, "database_list", workArgs)
	if !bytes.Contains(assets, []byte("fixture-b")) || bytes.Contains(assets, []byte("fixture-a")) ||
		!bytes.Contains(databases, []byte("grant-other")) || bytes.Contains(databases, []byte("grant-selected")) {
		t.Fatal("same-size resource replacement ignored")
	}
	edit(replacement, monitorOne, 200)
	f.reject(t, token.AccessToken, "database_list", workArgs)

	// A client may echo the original scopes after an edit. Refresh should
	// still succeed, reporting exactly what the user currently permits.
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "refresh_token": {token.RefreshToken}, "scope": {token.Scope}}
	next := f.exchange(t, refresh)
	current, err := f.service.Validate(t.Context(), next.AccessToken)
	if err != nil || current.ID != g.ID || !slices.Equal(current.Scopes, []string{"monitor"}) || current.AllResources ||
		!slices.Equal(current.HostIDs, []idgen.ID{101}) || len(current.DatabaseIDs) != 0 {
		t.Fatal("refresh restored previous permissions")
	}
	const shellOne = `"scopes":["shell"],"all_resources":false,"host_ids":["101"],"database_ids":[]`
	f.reject(t, next.AccessToken, "asset_list_execution_targets", args)
	edit(monitorOne, shellOne, 200)
	f.invoke(t, next.AccessToken, "asset_list_execution_targets", args)
	f.reject(t, next.AccessToken, "asset_get_metrics", args)
	edit(shellOne, all, 200)
	f.invoke(t, next.AccessToken, "asset_get_metrics", args)
	f.invoke(t, next.AccessToken, "database_list", workArgs)
	refresh.Set("refresh_token", next.RefreshToken)
	refresh.Set("scope", next.Scope)
	expanded := f.exchangeScope(t, refresh, token.Scope)
	assets, _ = f.invoke(t, expanded.AccessToken, "asset_list", workArgs)
	if !bytes.Contains(assets, []byte("fixture-b")) {
		t.Fatal("refresh lost expanded resource access")
	}
	var audits int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='mcp.grant.permissions' AND target=$1
AND detail->>'outcome'='succeeded' AND detail::text NOT LIKE '%office-fixture%'`, fmt.Sprint(g.ID)).Scan(&audits); err != nil || audits != 5 {
		t.Fatal("unexpected permission audit", err)
	}
}

func TestMCPOAuthGrantEditRespectsAccountRights(t *testing.T) {
	f := newMCPFixture(t)
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id) VALUES($1,101)", f.member.ID); err != nil {
		t.Fatal(err)
	}
	token := f.issue(t, f.member, "monitor", `["101"]`)
	g, err := f.service.Validate(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/oauth/grants/%d/permissions", g.ID)
	excluded := strings.Replace(monitorOne, "101", "102", 1)
	f.send(t, "PUT", path, permissionEdit(monitorOne, excluded), f.memberLogin, 403)
	const expanded = `"scopes":["monitor","shell"],"all_resources":true,"host_ids":[],"database_ids":[]`
	f.send(t, "PUT", path, permissionEdit(monitorOne, expanded), f.memberLogin, 200)
	assets, work := f.invoke(t, token, "asset_list", map[string]any{})
	if !bytes.Contains(assets, []byte("fixture-a")) || bytes.Contains(assets, []byte("fixture-b")) {
		t.Fatal("all resources exceeded the current user ACL")
	}
	f.reject(t, token, "asset_list_execution_targets", map[string]any{"work_id": work, "host_id": "101"})
}

func TestMCPOAuthGrantRenewal(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	first := f.exchange(t, f.grantCode(t))
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "refresh_token": {first.RefreshToken}}
	active := f.exchange(t, refresh)
	g, err := f.service.Validate(t.Context(), active.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/oauth/grants/%d/expiry", g.ID)
	for _, date := range []time.Time{g.ExpiresAt, g.ExpiresAt.Add(-time.Hour), time.Now().AddDate(1, 0, 1)} {
		f.send(t, "PUT", path, expiryEdit(g.ExpiresAt, date), f.adminLogin, 400)
	}
	var accessUntil time.Time
	if err := f.db.QueryRow("SELECT expires_at FROM mcp_oauth_tokens WHERE grant_id=$1 AND kind='access'", g.ID).Scan(&accessUntil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().In(time.FixedZone("UTC+8", 8*3600)).AddDate(0, 11, 0).Truncate(time.Second)
	w := f.send(t, "PUT", path, expiryEdit(g.ExpiresAt, deadline), f.adminLogin, 200)
	var updated oauth.AuthorizedApp
	if json.Unmarshal(w.Body.Bytes(), &updated) != nil || updated.ID != g.ID || !updated.ExpiresAt.Equal(deadline) ||
		!slices.Equal(updated.Scopes, g.Scopes) || !updated.AllResources || !updated.CreatedAt.Equal(g.CreatedAt) {
		t.Fatal("renewal changed the original grant or lost the selected instant")
	}
	f.send(t, "PUT", path, expiryEdit(g.ExpiresAt, deadline.Add(time.Hour)), f.adminLogin, 409)
	if _, err := f.service.Validate(t.Context(), active.AccessToken); err != nil {
		t.Fatal("renewal invalidated existing access token", err)
	}
	var ok bool
	if err := f.db.QueryRow(`SELECT
 (SELECT expires_at FROM mcp_oauth_clients WHERE client_id=$1) >= $2
 AND (SELECT expires_at FROM mcp_oauth_tokens WHERE grant_id=$3 AND kind='access') = $4
 AND (SELECT count(*) FROM mcp_oauth_tokens WHERE grant_id=$3 AND kind='refresh' AND expires_at=$2) = 2
 AND (SELECT count(*) FROM audit_logs WHERE action='mcp.grant.renew' AND target=$5 AND detail->>'outcome'='succeeded') = 1`,
		f.client, deadline, g.ID, accessUntil, fmt.Sprint(g.ID)).Scan(&ok); err != nil || !ok {
		t.Fatal("incorrect client, token lifetime or renewal audit", err)
	}

	// Simulate passing the old seven-day deadline without sleeping. The live
	// refresh token must survive cleanup, as must the replay marker for first.
	if _, err := f.db.Exec(`UPDATE mcp_grants SET expires_at=expires_at-interval '8 days';
UPDATE mcp_oauth_tokens SET expires_at=expires_at-interval '8 days';
UPDATE mcp_oauth_clients SET expires_at=expires_at-interval '8 days'`); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Expire(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.assertInvalid(t, active.AccessToken)
	refresh.Set("refresh_token", active.RefreshToken)
	next := f.exchange(t, refresh)
	if _, err := f.service.Validate(t.Context(), next.AccessToken); err != nil {
		t.Fatal(err)
	}
	refresh.Set("refresh_token", first.RefreshToken)
	f.send(t, "POST", "/api/oauth/token", refresh.Encode(), "", 400)
	f.assertInvalid(t, next.AccessToken)
}

func TestMCPOAuthConcurrentRenewal(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	initial := f.exchange(t, f.grantCode(t))
	g, err := f.service.Validate(t.Context(), initial.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/api/oauth/grants/%d/expiry", testIssuer, g.ID)
	start := make(chan struct{})
	status := make(chan int, 2)
	for _, days := range []int{30, 90} {
		body := expiryEdit(g.ExpiresAt, g.ExpiresAt.AddDate(0, 0, days))
		r := httptest.NewRequest("PUT", path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.adminLogin})
		r.Header.Set("Origin", testIssuer)
		r.Header.Set("Content-Type", "application/json")
		go func() {
			<-start
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, r)
			status <- w.Code
		}()
	}
	close(start)
	got := []int{<-status, <-status}
	slices.Sort(got)
	if !slices.Equal(got, []int{200, 409}) {
		t.Fatalf("expected one successful renewal and one conflict, got %v", got)
	}
}

func TestMCPOAuthGrantEditGuards(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	if _, err := f.db.Exec(`INSERT INTO hosts(id,name) VALUES (101,'selected')`); err != nil {
		t.Fatal(err)
	}
	code := f.grantCode(t)
	list := func(issued bool) oauth.Grant {
		t.Helper()
		var apps struct {
			Items     []oauth.AuthorizedApp `json:"items"`
			MaxExpiry time.Time             `json:"max_grant_expiry"`
		}
		w := f.send(t, "GET", "/api/oauth/grants", "", f.adminLogin, 200)
		if json.Unmarshal(w.Body.Bytes(), &apps) != nil || len(apps.Items) != 1 || apps.Items[0].Issued != issued ||
			apps.MaxExpiry.Before(time.Now().AddDate(0, 11, 0)) {
			t.Fatal("missing grant, issuance state or expiry bound")
		}
		return apps.Items[0].Grant
	}
	pending := list(false)
	grantPath := fmt.Sprintf("/api/oauth/grants/%d", pending.ID)
	edits := map[string]string{
		grantPath + "/permissions": permissionEdit(monitorAll, monitorOne),
		grantPath + "/expiry":      expiryEdit(pending.ExpiresAt, time.Now().AddDate(0, 10, 0)),
	}
	for path, body := range edits {
		f.send(t, "PUT", path, body, f.adminLogin, 400)
	}
	token := f.exchange(t, code)
	g := list(true)
	if g.ID != pending.ID {
		t.Fatal("grant changed after code redemption")
	}
	// Even a second user with access to the selected host cannot edit this grant.
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id) VALUES($1,101)", f.member.ID); err != nil {
		t.Fatal(err)
	}
	for path, body := range edits {
		f.send(t, "PUT", path, body, "", 401)
		f.send(t, "PUT", path, body, f.memberLogin, 400)
		f.send(t, "PUT", path, "{}", f.adminLogin, 400)
		f.send(t, "PUT", path, `{"note":"unexpected",`+body[1:], f.adminLogin, 400)
		r := httptest.NewRequest("PUT", testIssuer+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://other.example.org")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.adminLogin})
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s accepted a cross-origin edit", path)
		}
	}

	// Audit failure must roll back both edits, including the refresh token
	// and DCR registration extended as part of renewal.
	var clientExpiry time.Time
	if err := f.db.QueryRow("SELECT expires_at FROM mcp_oauth_clients WHERE client_id=$1", f.client).Scan(&clientExpiry); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`ALTER TABLE audit_logs ADD CONSTRAINT reject_edits CHECK(action NOT IN ('mcp.grant.permissions','mcp.grant.renew')) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	for path, body := range edits {
		f.send(t, "PUT", path, body, f.adminLogin, 503)
	}
	current, err := f.service.Validate(t.Context(), token.AccessToken)
	if err != nil || !current.AllResources || !current.ExpiresAt.Equal(g.ExpiresAt) {
		t.Fatal("grant changes survived audit failure", err)
	}
	var ok bool
	if err := f.db.QueryRow(`SELECT t.expires_at=g.expires_at AND c.expires_at=$2
FROM mcp_grants g JOIN mcp_oauth_clients c USING(client_id) JOIN mcp_oauth_tokens t ON t.grant_id=g.id
WHERE g.id=$1 AND t.kind='refresh' AND t.spent_at IS NULL`, g.ID, clientExpiry).Scan(&ok); err != nil || !ok {
		t.Fatal("credential extension survived audit failure", err)
	}
	if _, err := f.db.Exec("ALTER TABLE audit_logs DROP CONSTRAINT reject_edits"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE mcp_oauth_tokens SET expires_at=now() WHERE grant_id=$1 AND kind='refresh'", g.ID); err != nil {
		t.Fatal(err)
	}
	f.send(t, "PUT", grantPath+"/expiry", edits[grantPath+"/expiry"], f.adminLogin, 400)
	if _, err := f.db.Exec("UPDATE mcp_grants SET expires_at=now() WHERE id=$1", g.ID); err != nil {
		t.Fatal(err)
	}
	for path, body := range edits {
		f.send(t, "PUT", path, body, f.adminLogin, 400)
	}
	f.assertInvalid(t, token.AccessToken)
}
