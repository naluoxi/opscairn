package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func TestAuditHTTPFiltersPaginationAndAuthorization(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(983)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, password, err := audit.CreateUserWithRole(ctx, "audit-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, err := audit.Authenticate(ctx, admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := audit.CreateUser(ctx, "audit-user")
	if err != nil {
		t.Fatal(err)
	}
	_, userToken, err := audit.Authenticate(ctx, user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for index := 1; index <= 3; index++ {
		if _, err := db.Exec(`INSERT INTO audit_logs(id,actor,action,target,detail,created_at) VALUES($1,'audit-admin','credential.rename','42','{"version":1,"outcome":"succeeded","credential_id":"42"}',$2)`, index, base); err != nil {
			t.Fatal(err)
		}
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, authz.NewService(db, audit, ids), false, time.Hour, false).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	get := func(token, query string, status int) auth.AuditPage {
		t.Helper()
		req, _ := http.NewRequest("GET", server.URL+"/api/audit-logs?"+query, nil)
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("audit query status=%d want=%d", response.StatusCode, status)
		}
		var page auth.AuditPage
		if status == 200 {
			if response.Header.Get("Cache-Control") != "private, no-store" || json.NewDecoder(response.Body).Decode(&page) != nil {
				t.Fatal("invalid audit response or caching")
			}
		}
		return page
	}
	get("", "", 401)
	get(userToken, "", 403)
	get(userToken, "source=mcp", 403)
	optionsRequest, _ := http.NewRequest("GET", server.URL+"/api/audit-logs/options", nil)
	optionsRequest.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminToken})
	optionsResponse, err := server.Client().Do(optionsRequest)
	if err != nil {
		t.Fatal(err)
	}
	var options auth.AuditOptions
	if optionsResponse.StatusCode != 200 || json.NewDecoder(optionsResponse.Body).Decode(&options) != nil || len(options.Actions) == 0 || len(options.ResourceTypes) == 0 {
		t.Fatal("missing audit code choices")
	}
	optionsResponse.Body.Close()
	if len(options.Sources) != 2 || options.Sources[0].Value != "mcp" || options.Sources[1].Value != "ssh_gateway" {
		t.Fatalf("unexpected source options: %+v", options.Sources)
	}
	if options.Actions[0].Value == "" || options.ResourceTypes[0].Value == "" {
		t.Fatal("empty audit option code")
	}
	filter := url.Values{"actor": {admin.Username}, "action": {"credential.rename"}, "target": {"42"}, "limit": {"1"}, "start": {base.Add(-time.Second).Format(time.RFC3339Nano)}, "end": {base.Add(time.Second).Format(time.RFC3339Nano)}}
	page := get(adminToken, filter.Encode(), 200)
	if len(page.Items) != 1 || page.Items[0].ID != 3 || page.NextCursor == "" {
		t.Fatalf("stable initial page: %+v", page)
	}
	if err := audit.AuditEvent(ctx, admin.Username, "credential.rename", "42", auth.AuditDetail{Outcome: "succeeded", CredentialID: 42}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []idgen.ID{2, 1} {
		filter.Set("cursor", page.NextCursor)
		page = get(adminToken, filter.Encode(), 200)
		if len(page.Items) != 1 || page.Items[0].ID != want {
			t.Fatalf("pagination repeated/skipped a tie: %+v", page)
		}
		var detail map[string]any
		if json.Unmarshal(page.Items[0].Detail, &detail) != nil || detail["credential_id"] != "42" || detail["outcome"] != "succeeded" {
			t.Fatal("structured detail lost")
		}
	}
	if page.NextCursor != "" {
		t.Fatal("final page has a next cursor")
	}
	filter.Del("cursor")
	filter.Set("target", "missing")
	if empty := get(adminToken, filter.Encode(), 200); len(empty.Items) != 0 || empty.Items == nil {
		t.Fatal("empty query must return items:[]")
	}
	for _, query := range []string{"limit=101", "limit=0", "start=bad", "start=2026-02-01T00:00:00Z&end=2026-01-01T00:00:00Z", "cursor=bad"} {
		get(adminToken, query, 400)
	}
	filter.Set("target", "42")
	first := get(adminToken, filter.Encode(), 200)
	filter.Set("cursor", first.NextCursor)
	filter.Set("action", "different")
	get(adminToken, filter.Encode(), 400)
	// Snapshot names are event facts: later metadata edits/deletion cannot change
	// them, and the query never joins current resource tables to guess a name.
	name := `生产_%\密码`
	if _, err := db.Exec("INSERT INTO credentials(id,name,username,kind,ciphertext) VALUES(42,$1,'user','ssh_password','opaque')", name); err != nil {
		t.Fatal(err)
	}
	if err := audit.AuditEvent(ctx, admin.Username, "credential.rename", "named", auth.AuditDetail{
		Outcome: "succeeded", ResourceType: "credential", ResourceName: name, PreviousResourceName: "之前的名称",
	}); err != nil {
		t.Fatal(err)
	}
	if err := audit.AuditEvent(ctx, admin.Username, "credential.rename", "other", auth.AuditDetail{
		Outcome: "succeeded", ResourceType: "credential", ResourceName: "生产XX密码",
	}); err != nil {
		t.Fatal(err)
	}
	namedFilter := url.Values{"resource_type": {"credential"}, "resource_name": {`_%\`}, "limit": {"1"}}
	named := get(adminToken, namedFilter.Encode(), 200)
	if len(named.Items) != 1 || named.Items[0].Target != "named" || named.Items[0].Action != "credential.rename" || named.Items[0].Actor != admin.Username {
		t.Fatalf("snapshot or literal wildcard escaping changed: %+v", named)
	}
	if err := audit.AuditEvent(ctx, admin.Username, "credential.delete", "named", auth.AuditDetail{
		Outcome: "succeeded", ResourceType: "credential", ResourceName: "删除时的名称",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE credentials SET name='已经改名' WHERE id=42; DELETE FROM credentials WHERE id=42"); err != nil {
		t.Fatal(err)
	}
	again := get(adminToken, namedFilter.Encode(), 200)
	var snapshot auth.AuditDetail
	if len(again.Items) != 1 || json.Unmarshal(again.Items[0].Detail, &snapshot) != nil ||
		snapshot.ResourceName != name || snapshot.PreviousResourceName != "之前的名称" {
		t.Fatal("later resource change rewrote the recorded snapshot")
	}
	// Even a code outside the filter catalogue remains queryable by exact match.
	const unknown = "future.internal.operation"
	if err := audit.AuditEvent(ctx, admin.Username, unknown, "known-target", auth.AuditDetail{Outcome: "unknown"}); err != nil {
		t.Fatal(err)
	}
	unlisted := get(adminToken, "action="+unknown, 200)
	if len(unlisted.Items) != 1 || unlisted.Items[0].Action != unknown {
		t.Fatalf("exact action query rejected an unlisted code: %+v", unlisted)
	}
	get(adminToken, "resource_type=not_registered", 400)
	for _, action := range []string{"ssh_gateway.key.add", "sshXgateway.key.add", "ssh_gateway"} {
		if err := audit.AuditEvent(ctx, admin.Username, action, "ssh-test", auth.AuditDetail{Outcome: "succeeded"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := get(adminToken, "source=ssh_gateway", 200); len(got.Items) != 1 || got.Items[0].Action != "ssh_gateway.key.add" {
		t.Fatal("SSH gateway must match the exact namespace")
	}
	// Include every MCP event (even unknown historical codes), never similarly
	// named actions or unrelated events against the same resource type.
	for _, action := range []string{"mcp.tool.start", "mcp.tool.finish", "mcp.future.action", "mcp2.start", "mcp", "system.mcp.test"} {
		if err := audit.AuditEvent(ctx, admin.Username, action, "fixture-mcp", auth.AuditDetail{
			Outcome: "succeeded", ResourceType: "mcp_grant", ResourceName: "Example client",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if all := get(adminToken, "target=fixture-mcp", 200); len(all.Items) != 6 {
		t.Fatal("unfiltered queries must still include all action namespaces")
	}
	mcp := get(adminToken, "source=mcp&limit=2", 200)
	if len(mcp.Items) != 2 || mcp.Items[0].Action != "mcp.future.action" || mcp.Items[1].Action != "mcp.tool.finish" || mcp.NextCursor == "" {
		t.Fatalf("unexpected MCP page: %+v", mcp)
	}
	next := "limit=2&cursor=" + url.QueryEscape(mcp.NextCursor)
	get(adminToken, next, 400)
	if last := get(adminToken, next+"&source=mcp", 200); len(last.Items) != 1 || last.Items[0].Action != "mcp.tool.start" || last.NextCursor != "" {
		t.Fatalf("unexpected final MCP page: %+v", last)
	}
	narrow := get(adminToken, "source=mcp&resource_type=mcp_grant&resource_name=client&action=mcp.tool.finish", 200)
	if len(narrow.Items) != 1 || narrow.Items[0].Action != "mcp.tool.finish" {
		t.Fatal("MCP source must compose with exact action and resource filters")
	}
	if other := get(adminToken, "source=mcp&action=credential.rename", 200); len(other.Items) != 0 {
		t.Fatal("exact actions cannot override a source filter")
	}
	for _, query := range []string{"source=other", "source=mcp.", "source=mcp%25", "source=mcp%00"} {
		get(adminToken, query, 400)
	}
	if _, err := db.Exec("UPDATE users SET role='user' WHERE id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	get(adminToken, fmt.Sprintf("limit=%d", 1), 403)
}
