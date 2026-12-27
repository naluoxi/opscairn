package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const testIssuer = "https://panel.example.com"
const testResource = testIssuer + "/api/mcp"
const testCallback = "http://127.0.0.1:41327/callback?instance=ops"

type oauthFixture struct {
	db                      *sql.DB
	service                 *oauth.Service
	router                  *gin.Engine
	admin, member           *auth.User
	adminLogin, memberLogin string
	client                  string
}

func newOAuthFixture(t *testing.T) *oauthFixture {
	t.Helper()
	db := terminalTestDB(t)
	ids, err := idgen.New(861)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	svc := oauth.New(db, ids, audit, access)
	router := gin.New()
	s := NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, true).WithOAuth(svc)
	if err := s.Register(router); err != nil {
		t.Fatal(err)
	}
	login := func(role string) (*auth.User, string) {
		u, password, err := audit.CreateUserWithRole(t.Context(), "mcp-"+role, role)
		if err != nil {
			t.Fatal(err)
		}
		_, cookie, err := audit.Authenticate(t.Context(), u.Username, password)
		if err != nil {
			t.Fatal(err)
		}
		return u, cookie
	}
	f := &oauthFixture{db: db, service: svc, router: router}
	f.admin, f.adminLogin = login("admin")
	f.member, f.memberLogin = login("user")
	return f
}

func (f *oauthFixture) send(t *testing.T, method, path, body, login string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, testIssuer+path, strings.NewReader(body))
	if login != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: login})
		r.Header.Set("Origin", testIssuer)
	}
	r.Header.Set("Content-Type", "application/json")
	if path == "/api/oauth/token" || path == "/api/oauth/revoke" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s status=%d, want %d (response withheld)", method, r.URL.Path, w.Code, want)
	}
	return w
}

func (f *oauthFixture) enable(t *testing.T) {
	t.Helper()
	f.send(t, "PUT", "/api/settings/mcp", `{"version":"1","enabled":true,"origin":"`+testIssuer+`"}`, f.adminLogin, 200)
	w := f.send(t, "POST", "/api/oauth/register", `{"client_name":"CLI","redirect_uris":["http://127.0.0.1/callback?instance=ops"],"token_endpoint_auth_method":"none"}`, "", 201)
	var c oauth.Client
	if json.Unmarshal(w.Body.Bytes(), &c) != nil || c.ID == "" || c.AuthMethod != "none" {
		t.Fatal("failed registration")
	}
	f.client = c.ID
}

func (f *oauthFixture) authorize(t *testing.T) (string, url.Values) {
	t.Helper()
	return f.authorizeWithScope(t, "monitor shell offline_access database.read")
}

func (f *oauthFixture) authorizeWithScope(t *testing.T, scope ...string) (string, url.Values) {
	t.Helper()
	return f.authorizeAs(t, f.admin, f.adminLogin, scope...)
}

func (f *oauthFixture) authorizeAs(t *testing.T, actor *auth.User, login string, scope ...string) (string, url.Values) {
	t.Helper()
	verifier := secrets.RandomHex(32)
	digest := sha256.Sum256([]byte(verifier))
	authorize := url.Values{
		"client_id": {f.client}, "response_type": {"code"}, "redirect_uri": {testCallback}, "resource": {testResource},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"},
		"state": {"opaque+state/=="},
	}
	authorize["scope"] = scope
	w := f.send(t, "GET", "/api/oauth/authorize?"+authorize.Encode(), "", "", 302)
	target, err := url.Parse(w.Header().Get("Location"))
	if err != nil || target.IsAbs() || target.Path != "/oauth/consent" || len(target.Query()) != 1 {
		t.Fatal("unsafe SPA redirect")
	}
	handle := target.Query().Get("request_id")
	w = f.send(t, "GET", "/api/oauth/consent?request_id="+handle, "", login, 200)
	var req oauth.Consent
	if json.Unmarshal(w.Body.Bytes(), &req) != nil || req.ClientID != f.client || req.RedirectURI != testCallback ||
		req.MaxGrantExpiry.Before(time.Now().AddDate(0, 11, 0)) || req.Registration != "dcr" || req.UserID != actor.ID || !slices.Equal(req.Scopes, oauth.ScopesFor(actor)) {
		t.Fatal("consent identity, redirect or permission catalog mismatch")
	}
	return handle, url.Values{"grant_type": {"authorization_code"}, "client_id": {f.client}, "redirect_uri": {testCallback},
		"resource": {testResource}, "code_verifier": {verifier}}
}

func (f *oauthFixture) decide(t *testing.T, handle, fields, session string, status int) url.Values {
	t.Helper()
	body := `{"request_id":"` + handle + `",` + fields + `}`
	w := f.send(t, "POST", "/api/oauth/consent", body, session, status)
	if status != 200 {
		return nil
	}
	var result struct {
		RedirectURI string `json:"redirect_uri"`
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal("no redirect")
	}
	u, err := url.Parse(result.RedirectURI)
	if err != nil || !strings.HasPrefix(result.RedirectURI, testCallback+"&") || u.Query().Get("state") != "opaque+state/==" || u.Query().Get("iss") != testIssuer {
		t.Fatal("redirect, issuer or state mismatch")
	}
	return u.Query()
}

func expiryField(days int) string {
	return fmt.Sprintf(`"expires_at":%q`, time.Now().UTC().AddDate(0, 0, days).Format(time.RFC3339))
}

func TestMCPOAuthGrantExpiry(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	handle, params := f.authorize(t)
	const fields = `"allow":true,"scopes":["monitor"],"all_resources":true,`
	for _, invalid := range []string{expiryField(-1), expiryField(367), `"days":7`, `"expires_at":"bad"`} {
		f.decide(t, handle, fields+invalid, f.adminLogin, 400)
	}
	deadline := time.Now().In(time.FixedZone("UTC+8", 8*3600)).AddDate(0, 10, 0).Truncate(time.Second)
	response := f.decide(t, handle, fields+fmt.Sprintf(`"expires_at":%q`, deadline.Format(time.RFC3339)), f.adminLogin, 200)
	params.Set("code", response.Get("code"))
	token := f.exchange(t, params)
	grant, err := f.service.Validate(t.Context(), token.AccessToken)
	if err != nil || !grant.ExpiresAt.Equal(deadline) {
		t.Fatal("grant did not retain the selected instant")
	}
	var valid bool
	if err := f.db.QueryRow("SELECT expires_at >= $1 FROM mcp_oauth_clients WHERE client_id=$2", deadline, grant.ClientID).Scan(&valid); err != nil || !valid {
		t.Fatal("client registration expired before the grant")
	}
}

func (f *oauthFixture) grantCode(t *testing.T) url.Values {
	t.Helper()
	handle, exchange := f.authorize(t)
	result := f.decide(t, handle, `"allow":true,"scopes":["monitor"],"all_resources":true,`+expiryField(7), f.adminLogin, 200)
	exchange.Set("code", result.Get("code"))
	return exchange
}

func (f *oauthFixture) exchange(t *testing.T, params url.Values) oauth.TokenResponse {
	t.Helper()
	return f.exchangeScope(t, params, "monitor")
}

func (f *oauthFixture) exchangeScope(t *testing.T, params url.Values, wantScope string) oauth.TokenResponse {
	t.Helper()
	w := f.send(t, "POST", "/api/oauth/token", params.Encode(), "", 200)
	var tokens oauth.TokenResponse
	if json.Unmarshal(w.Body.Bytes(), &tokens) != nil || tokens.TokenType != "Bearer" || tokens.Scope != wantScope ||
		tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.ExpiresIn <= 0 || tokens.ExpiresIn > 3600 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("bad token response")
	}
	return tokens
}

func (f *oauthFixture) assertInvalid(t *testing.T, token string) {
	t.Helper()
	if _, err := f.service.Validate(t.Context(), token); !errors.Is(err, oauth.ErrInvalidGrant) {
		t.Fatalf("expected invalid credential, got %v", err)
	}
}

func TestMCPOAuthClientScopeHints(t *testing.T) {
	if slices.Contains(oauth.Scopes(), "web") {
		t.Fatal("retired web scope advertised")
	}
	f := newOAuthFixture(t)
	f.enable(t)
	// The user selects both permissions, regardless of the client's hint.
	// Unknown tokens are permitted here, not in a user's consent decision.
	for _, hint := range [][]string{nil, {""}, {"monitor"}, {"legacy:client offline_access"}, {"monitor web"}, {"files.write"}} {
		handle, params := f.authorizeWithScope(t, hint...)
		approved := f.decide(t, handle, `"allow":true,"scopes":["monitor","memory"],"all_resources":true,`+expiryField(7), f.adminLogin, 200)
		params.Set("code", approved.Get("code"))
		params["scope"] = hint
		first := f.exchangeScope(t, params, "monitor memory")
		refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "refresh_token": {first.RefreshToken}, "scope": hint}
		next := f.exchangeScope(t, refresh, "monitor memory")
		g, err := f.service.Validate(t.Context(), next.AccessToken)
		if err != nil || !slices.Equal(g.Scopes, []string{"monitor", "memory"}) {
			t.Fatal("client scope changed consent")
		}
	}
}

func TestMCPOAuthMalformedScope(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	authorize := url.Values{"client_id": {f.client}, "resource": {testResource}, "response_type": {"code"}, "redirect_uri": {testCallback},
		"code_challenge": {strings.Repeat("A", 43)}, "code_challenge_method": {"S256"}}
	code := f.grantCode(t)
	token := f.exchange(t, f.grantCode(t))
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "refresh_token": {token.RefreshToken}}
	for _, bad := range [][]string{{"monitor", "shell"}, {"monitor  shell"}, {`bad"scope`}, {`bad\scope`}, {"monitor\tshell"}} {
		authorize["scope"], code["scope"], refresh["scope"] = bad, bad, bad
		for _, w := range []*httptest.ResponseRecorder{
			f.send(t, "GET", "/api/oauth/authorize?"+authorize.Encode(), "", "", 400),
			f.send(t, "POST", "/api/oauth/token", code.Encode(), "", 400),
			f.send(t, "POST", "/api/oauth/token", refresh.Encode(), "", 400),
		} {
			if !strings.Contains(w.Body.String(), `"error":"invalid_request"`) {
				t.Fatal("unexpected malformed scope error")
			}
		}
	}
	// Invalid syntax must not consume a code or rotate a refresh token.
	code.Del("scope")
	refresh.Del("scope")
	f.exchange(t, code)
	f.exchange(t, refresh)
}

func TestMCPSettingsAndDiscovery(t *testing.T) {
	f := newOAuthFixture(t)
	const path = "/api/settings/mcp"
	const resourceDiscovery = "/.well-known/oauth-protected-resource/api/mcp"
	const serverDiscovery = "/.well-known/oauth-authorization-server"
	f.send(t, "GET", resourceDiscovery, "", "", 404)
	f.send(t, "GET", serverDiscovery, "", "", 404)
	f.send(t, "POST", "/api/oauth/register", "{}", "", 404)
	f.send(t, "GET", path, "", "", 401)
	f.send(t, "GET", path, "", f.memberLogin, 403)
	f.send(t, "PUT", path, `{"version":"1","enabled":true,"origin":"https://example.com"}`, f.memberLogin, 403)
	f.send(t, "PUT", path, `{"version":"1","enabled":true,"origin":"http://example.com"}`, f.adminLogin, 400)
	f.enable(t)
	f.send(t, "PUT", path, `{"version":"1","enabled":false}`, f.adminLogin, 409)
	for _, body := range []string{`{"version":"2"}`, `{"enabled":false}`, `{"version":"2","enabled":null}`, `{"version":"2","enabled":false,"unknown":true}`} {
		f.send(t, "PUT", path, body, f.adminLogin, 400)
	}
	csp := httptest.NewRecorder()
	f.router.ServeHTTP(csp, httptest.NewRequest("GET", testIssuer+"/oauth/consent", nil))
	if csp.Header().Get("Content-Security-Policy") != "frame-ancestors 'none'" || csp.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("consent page missing frame or referrer protection")
	}
	for route, expected := range map[string]map[string]string{
		resourceDiscovery: {"resource": testResource},
		serverDiscovery: {"issuer": testIssuer, "authorization_endpoint": testIssuer + "/api/oauth/authorize",
			"registration_endpoint": testIssuer + "/api/oauth/register", "token_endpoint": testIssuer + "/api/oauth/token", "revocation_endpoint": testIssuer + "/api/oauth/revoke"},
	} {
		w := f.send(t, "GET", route, "", "", 200)
		var metadata map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &metadata); err != nil {
			t.Fatal(err)
		}
		for field, value := range expected {
			if metadata[field] != value {
				t.Errorf("incorrect %s", field)
			}
		}
		r := httptest.NewRequest("GET", "https://other.example.org"+route, nil)
		r.Header.Set("X-Forwarded-Host", "panel.example.com")
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, r)
		if out.Code != 404 {
			t.Fatal("accepted incorrect origin")
		}
	}
	f.send(t, "POST", "/api/oauth/register", `{"redirect_uris":["javascript:alert(1)"]}`, "", 400)
	f.send(t, "POST", "/api/oauth/register", `{"redirect_uris":["https://example.org/callback"],"token_endpoint_auth_method":"client_secret_basic"}`, "", 400)
	for _, query := range []string{"client_id=x", "response_type=token", "code_challenge_method=plain",
		"redirect_uri=http://127.0.0.1:4000/other", "resource=https://attacker.example.org/api/mcp", "response_mode=fragment", "resource=", "request_uri=https://other.example.com", "code_challenge=bad"} {
		base := url.Values{"client_id": {f.client}, "resource": {testResource}, "response_type": {"code"}, "redirect_uri": {testCallback},
			"code_challenge": {strings.Repeat("A", 43)}, "code_challenge_method": {"S256"}}
		key, value, _ := strings.Cut(query, "=")
		base.Set(key, value)
		if w := f.send(t, "GET", "/api/oauth/authorize?"+base.Encode(), "", "", 400); w.Header().Get("Location") != "" {
			t.Fatal("redirected on invalid authorization request")
		}
	}
}

func TestMCPOAuthConsentAndRotation(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	ctx := t.Context()
	if _, err := f.db.Exec(`INSERT INTO hosts(id,name) VALUES(101,'selected'),(102,'unselected');
    INSERT INTO database_credentials VALUES(7,'placeholder');
    INSERT INTO database_connections(id,name,engine,address,port,database_name,username,tls_mode,credential_id)
    VALUES(104,'db','postgres','localhost',5432,'example','user','require',7)`); err != nil {
		t.Fatal(err)
	}
	handle, params := f.authorize(t)
	f.send(t, "GET", "/api/oauth/consent?request_id="+handle, "", f.memberLogin, 410)
	f.decide(t, handle, `"allow":false`, f.memberLogin, 410)
	f.decide(t, handle, `"allow":true,"scopes":["web"],"all_resources":true,`+expiryField(1), f.adminLogin, 400)
	f.decide(t, handle, `"allow":true,"scopes":["invalid"],"all_resources":true,`+expiryField(1), f.adminLogin, 400)
	f.decide(t, handle, `"allow":true,"scopes":["shell"],"host_ids":["103"],`+expiryField(1), f.adminLogin, 403)
	f.decide(t, handle, `"allow":true,"scopes":["shell"],"database_ids":["103"],`+expiryField(1), f.adminLogin, 403)

	r := httptest.NewRequest("POST", testIssuer+"/api/oauth/consent", strings.NewReader(`{"request_id":"`+handle+`","allow":false}`))
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.adminLogin})
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("accepted consent without origin")
	}
	r.Header.Set("Origin", "https://other.example.org")
	w = httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("accepted cross-origin consent")
	}

	approved := f.decide(t, handle, `"allow":true,"scopes":["monitor"],"host_ids":["101"],"database_ids":["104"],`+expiryField(1), f.adminLogin, 200)
	f.decide(t, handle, `"allow":false`, f.adminLogin, 410)
	params.Set("code", approved.Get("code"))
	for field, bad := range map[string]string{"client_id": "other", "redirect_uri": "http://127.0.0.1:5555/callback?instance=ops",
		"resource": "https://other.example.org/api/mcp", "code_verifier": secrets.RandomHex(32)} {
		original := params.Get(field)
		params.Set(field, bad)
		f.send(t, "POST", "/api/oauth/token", params.Encode(), "", 400)
		if original == "" {
			params.Del(field)
		} else {
			params.Set(field, original)
		}
	}
	f.send(t, "POST", "/api/oauth/token", params.Encode()+"&code=another", "", 400)
	first := f.exchange(t, params)
	g, err := f.service.Validate(ctx, first.AccessToken)
	if err != nil || !g.HasScope("monitor") || g.HasScope("shell") || g.Actor.ID != f.admin.ID || g.ClientID != f.client ||
		g.AllResources || !g.AllowsHost(101) || g.AllowsHost(102) || g.AllowsDatabase(101) || !g.AllowsDatabase(104) {
		t.Fatalf("wrong owner, scope or resource selector: %v", err)
	}
	f.assertInvalid(t, first.RefreshToken)
	f.assertInvalid(t, params.Get("code"))
	f.assertInvalid(t, f.adminLogin)
	f.send(t, "GET", "/api/auth/me", "", first.AccessToken, 401)
	f.send(t, "DELETE", fmt.Sprintf("/api/oauth/grants/%d", g.ID), "", f.memberLogin, 400)
	grants := f.send(t, "GET", "/api/oauth/grants", "", f.adminLogin, 200)
	var listing struct {
		Items []oauth.Grant `json:"items"`
	}
	if json.Unmarshal(grants.Body.Bytes(), &listing) != nil || len(listing.Items) != 1 || listing.Items[0].ID != g.ID || listing.Items[0].LastUsedAt == nil {
		t.Fatal("grant missing from owner list")
	}
	others := f.send(t, "GET", "/api/oauth/grants", "", f.memberLogin, 200)
	if strings.Contains(others.Body.String(), f.client) {
		t.Fatal("other user can see application")
	}

	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "resource": {testResource}, "refresh_token": {first.RefreshToken}}
	second := f.exchange(t, refresh)
	f.assertInvalid(t, first.AccessToken)
	if _, err := f.service.Validate(ctx, second.AccessToken); err != nil {
		t.Fatal(err)
	}
	f.send(t, "POST", "/api/oauth/token", refresh.Encode(), "", 400)
	f.assertInvalid(t, second.AccessToken)
	if _, err := f.service.Check(ctx, g.ID); !errors.Is(err, oauth.ErrInvalidGrant) {
		t.Fatal("refresh replay did not revoke grant")
	}
	var dbText string
	if err := f.db.QueryRow(`SELECT COALESCE(string_agg(row_to_json(a)::text,''),'') FROM audit_logs a`).Scan(&dbText); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{first.AccessToken, second.RefreshToken, f.adminLogin, params.Get("code"), params.Get("code_verifier"), handle} {
		for _, material := range []string{secret, secrets.Hash(secret)} {
			if strings.Contains(dbText, material) || strings.Contains(grants.Body.String(), material) {
				t.Fatal("credential leaked in ordinary audit or grant list")
			}
		}
	}
}

func TestMCPOAuthRevocation(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	ctx := t.Context()
	handle, _ := f.authorize(t)
	denied := f.decide(t, handle, `"allow":false`, f.adminLogin, 200)
	if denied.Get("error") != "access_denied" || denied.Has("code") {
		t.Fatal("bad rejection redirect")
	}
	code := f.grantCode(t)
	replayed := f.exchange(t, code)
	f.send(t, "POST", "/api/oauth/token", code.Encode(), "", 400)
	f.assertInvalid(t, replayed.AccessToken)

	first := f.exchange(t, f.grantCode(t))
	second := f.exchange(t, f.grantCode(t))
	g, err := f.service.Validate(ctx, first.AccessToken)
	if err != nil || !g.AllowsDatabase(102) || !g.AllowsHost(101) {
		t.Fatal("all-resource grant invalid")
	}
	f.send(t, "DELETE", fmt.Sprintf("/api/oauth/grants/%d", g.ID), "", f.adminLogin, 204)
	f.assertInvalid(t, first.AccessToken)
	if _, err := f.service.Validate(ctx, second.AccessToken); err != nil {
		t.Fatal("revocation affected a different grant")
	}
	for range 2 {
		f.send(t, "POST", "/api/oauth/revoke", url.Values{"client_id": {f.client}, "token": {second.RefreshToken}}.Encode(), "", 200)
	}
	f.assertInvalid(t, second.AccessToken)

	third := f.exchange(t, f.grantCode(t))
	pending, _ := f.authorize(t)
	f.send(t, "PUT", "/api/settings/mcp", `{"version":"2","enabled":false,"origin":"`+testIssuer+`"}`, f.adminLogin, 200)
	f.assertInvalid(t, third.AccessToken)
	f.send(t, "PUT", "/api/settings/mcp", `{"version":"3","enabled":true,"origin":"`+testIssuer+`"}`, f.adminLogin, 200)
	f.assertInvalid(t, third.AccessToken)
	f.decide(t, pending, `"allow":false`, f.adminLogin, 410)
}

func TestMCPOAuthConcurrentRedemption(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	v, err := f.service.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	code := f.grantCode(t)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			_, err := f.service.Exchange(context.Background(), v, code)
			results <- err
		})
	}
	wg.Wait()
	first, second := <-results, <-results
	if !(first == nil && errors.Is(second, oauth.ErrInvalidGrant) || second == nil && errors.Is(first, oauth.ErrInvalidGrant)) {
		t.Fatalf("authorization code redeemed incorrectly: %v, %v", first, second)
	}
}

func TestMCPOAuthRegistrationLimit(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	// All public registration attempts count. Untrusted forwarding headers
	// cannot partition the counter or exhaust an unrelated token budget.
	for range 29 {
		f.send(t, "POST", "/api/oauth/register", "{}", "", 400)
	}
	r := httptest.NewRequest("POST", testIssuer+"/api/oauth/register", strings.NewReader(`{"redirect_uris":["http://localhost/callback"]}`))
	r.Header.Set("X-Forwarded-For", "203.0.113.21")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	if w.Code != 429 {
		t.Fatalf("registration rate limit status=%d", w.Code)
	}
	f.exchange(t, f.grantCode(t))
}

func TestMCPOAuthCleanupAndSecurityChanges(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	ctx := t.Context()
	expire := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	handle, _ := f.authorize(t)
	expire("UPDATE mcp_oauth_requests SET expires_at=now()")
	f.decide(t, handle, `"allow":false`, f.adminLogin, 410)
	code := f.grantCode(t)
	expire("UPDATE mcp_oauth_tokens SET expires_at=now()")
	f.send(t, "POST", "/api/oauth/token", code.Encode(), "", 400)
	expire("UPDATE mcp_grants SET created_at=now()-interval '2 hours'")
	if err := f.service.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	var remaining bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM mcp_oauth_tokens) OR EXISTS(SELECT 1 FROM mcp_oauth_requests)
        OR EXISTS(SELECT 1 FROM mcp_grants) OR NOT EXISTS(SELECT 1 FROM mcp_oauth_clients)`).Scan(&remaining); err != nil || remaining {
		t.Fatalf("incorrect cleanup: %v", err)
	}
	tokens := f.exchange(t, f.grantCode(t))
	g, err := f.service.Validate(ctx, tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	expire("UPDATE mcp_oauth_tokens SET expires_at=now() WHERE kind='access'")
	f.assertInvalid(t, tokens.AccessToken)
	if _, err := f.service.Check(ctx, g.ID); err != nil {
		t.Fatal("access lifetime confused with grant lifetime")
	}
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "resource": {testResource}, "refresh_token": {tokens.RefreshToken}}
	next := f.exchange(t, refresh)
	expire("UPDATE mcp_grants SET expires_at=now() WHERE id=$1", g.ID)
	f.assertInvalid(t, next.AccessToken)
	if _, err := f.service.Check(ctx, g.ID); !errors.Is(err, oauth.ErrInvalidGrant) {
		t.Fatal("expired grant still active")
	}

	tokens = f.exchange(t, f.grantCode(t))
	expire("UPDATE users SET enabled=false WHERE id=$1", f.admin.ID)
	f.assertInvalid(t, tokens.AccessToken)
	expire("UPDATE users SET enabled=true WHERE id=$1", f.admin.ID)
	f.assertInvalid(t, tokens.AccessToken)
	refresh.Set("refresh_token", tokens.RefreshToken)
	f.send(t, "POST", "/api/oauth/token", refresh.Encode(), "", 400)
}

func TestMCPOAuthAtomicAuditAndIssuerChange(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	ctx := t.Context()
	code := f.grantCode(t)
	handle, _ := f.authorize(t)
	const change = `{"enabled":true,"version":"2","origin":"https://other.example.org"}`
	if _, err := f.db.Exec(`ALTER TABLE audit_logs ADD CONSTRAINT reject_mcp CHECK(action NOT LIKE 'mcp.%') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	f.send(t, "POST", "/api/oauth/token", code.Encode(), "", 503)
	f.decide(t, handle, `"allow":true,"all_resources":true,"scopes":["monitor"],`+expiryField(7), f.adminLogin, 503)
	f.send(t, "PUT", "/api/settings/mcp", change, f.adminLogin, 503)
	if _, err := f.db.Exec("ALTER TABLE audit_logs DROP CONSTRAINT reject_mcp"); err != nil {
		t.Fatal(err)
	}
	// Failed audit must leave the consent, issuer and code untouched.
	f.decide(t, handle, `"allow":false`, f.adminLogin, 200)
	tokens := f.exchange(t, code)
	var rows string
	if err := f.db.QueryRow(`SELECT string_agg(row_to_json(t)::text,'') FROM mcp_oauth_tokens t`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{tokens.AccessToken, tokens.RefreshToken, code.Get("code")} {
		if strings.Contains(rows, raw) || !strings.Contains(rows, secrets.Hash(raw)) {
			t.Fatal("credential not stored solely as a digest")
		}
	}
	v, err := f.service.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.send(t, "PUT", "/api/settings/mcp", change, f.adminLogin, 200)
	f.assertInvalid(t, tokens.AccessToken)
	f.send(t, "GET", "/.well-known/oauth-authorization-server", "", "", 404)
	if _, err := f.service.Register(ctx, v, oauth.Client{RedirectURIs: []string{testCallback}}); !errors.Is(err, oauth.ErrDisabled) {
		t.Fatal("in-flight registration accepted after issuer changed")
	}
}

// A missing refresh resource means the already-bound resource. Neither an
// explicit mismatch nor a missing resource in an earlier step is equivalent.
func TestMCPOAuthRefreshResource(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	auth := url.Values{"client_id": {f.client}, "response_type": {"code"}, "redirect_uri": {testCallback},
		"code_challenge": {strings.Repeat("A", 43)}, "code_challenge_method": {"S256"}}
	expectTargetError := func(w *httptest.ResponseRecorder) {
		t.Helper()
		var result struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Error != "invalid_target" {
			t.Fatal("expected invalid_target")
		}
	}
	expectTargetError(f.send(t, "GET", "/api/oauth/authorize?"+auth.Encode(), "", "", 400))
	const endpoint = "/api/oauth/token"
	code := f.grantCode(t)
	code.Del("resource")
	expectTargetError(f.send(t, "POST", endpoint, code.Encode(), "", 400))
	code.Set("resource", testResource)
	tokens := f.exchange(t, code)
	grant, err := f.service.Validate(t.Context(), tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "refresh_token": {tokens.RefreshToken}}
	for _, v := range []string{"", testResource + "/", "https://other.example.com/api/mcp"} {
		refresh.Set("resource", v)
		expectTargetError(f.send(t, "POST", endpoint, refresh.Encode(), "", 400))
	}
	refresh["resource"] = []string{testResource, testResource}
	f.send(t, "POST", endpoint, refresh.Encode(), "", 400)
	refresh.Del("resource")
	refresh.Set("client_id", "different")
	f.send(t, "POST", endpoint, refresh.Encode(), "", 400)
	refresh.Set("client_id", f.client)
	next := f.exchange(t, refresh)
	f.assertInvalid(t, tokens.AccessToken)
	renewed, err := f.service.Validate(t.Context(), next.AccessToken)
	if err != nil || renewed.ID != grant.ID || renewed.ClientID != grant.ClientID || !slices.Equal(renewed.Scopes, grant.Scopes) || !renewed.ExpiresAt.Equal(grant.ExpiresAt) {
		t.Fatal("refresh changed the original grant")
	}
	f.send(t, "POST", endpoint, refresh.Encode(), "", 400)
	f.assertInvalid(t, next.AccessToken)
}

func TestMCPOAuthLogoAccess(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	handle, params := f.authorize(t)
	path := "/api/oauth/consent/logo?request_id=" + handle
	f.send(t, "GET", path, "", "", 401)
	f.send(t, "GET", path, "", f.memberLogin, 404)
	f.send(t, "GET", path, "", f.adminLogin, 204)
	if _, err := f.db.Exec("UPDATE mcp_oauth_requests SET session_hash=NULL WHERE request_hash=$1", secrets.Hash(handle)); err != nil {
		t.Fatal(err)
	}
	f.send(t, "GET", path, "", f.memberLogin, 404)
	f.send(t, "GET", "/api/oauth/consent?request_id="+handle, "", f.adminLogin, 200)
	result := f.decide(t, handle, `"allow":true,"scopes":["monitor"],"all_resources":true,`+expiryField(1), f.adminLogin, 200)
	f.send(t, "GET", path, "", f.adminLogin, 404)
	params.Set("code", result.Get("code"))
	tokens := f.exchange(t, params)
	g, err := f.service.Validate(t.Context(), tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	path = fmt.Sprintf("/api/oauth/grants/%d/logo", g.ID)
	f.send(t, "GET", path, "", "", 401)
	f.send(t, "GET", path, "", f.memberLogin, 404)
	w := f.send(t, "GET", path+"?url=https://other.example.com/ignored", "", f.adminLogin, 204)
	if w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatal("logo response lacks privacy headers")
	}
	if err := f.service.RevokeGrant(t.Context(), f.admin, g.ID); err != nil {
		t.Fatal(err)
	}
	f.send(t, "GET", path, "", f.adminLogin, 404)
}

func TestMCPOAuthGrantNote(t *testing.T) {
	f := newOAuthFixture(t)
	f.enable(t)
	handle, exchange := f.authorize(t)
	fields := `"allow":true,"scopes":["monitor"],"all_resources":true,` + expiryField(7) + `,"note":`
	for _, invalid := range []string{"a\nb", strings.Repeat("端", 65)} {
		f.decide(t, handle, fields+fmt.Sprintf("%q", invalid), f.adminLogin, 400)
	}
	result := f.decide(t, handle, fields+`"  office-fixture  "`, f.adminLogin, 200)
	if strings.Contains(result.Encode(), "office-fixture") {
		t.Fatal("note in callback")
	}
	exchange.Set("code", result.Get("code"))
	tokens := f.exchange(t, exchange)
	g, err := f.service.Validate(t.Context(), tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	// A second authorization of the same client starts without a note.
	f.exchange(t, f.grantCode(t))
	const list = "/api/oauth/grants"
	check := func(want string) {
		t.Helper()
		var got struct {
			Items []oauth.AuthorizedApp `json:"items"`
		}
		if json.Unmarshal(f.send(t, "GET", list, "", f.adminLogin, 200).Body.Bytes(), &got) != nil || len(got.Items) != 2 || got.Items[1].ID != g.ID || got.Items[1].Note != want || got.Items[0].Note != "" {
			t.Fatal("incorrect grant notes")
		}
	}
	check("office-fixture")
	path := fmt.Sprintf("%s/%d/note", list, g.ID)
	const update = `{"previous_note":"office-fixture","note":"home-fixture"}`
	f.send(t, "PUT", path, update, "", 401)
	f.send(t, "PUT", path, update, f.memberLogin, 400)
	if strings.Contains(f.send(t, "GET", list, "", f.memberLogin, 200).Body.String(), "office-fixture") {
		t.Fatal("other user saw note")
	}
	for _, bad := range []string{`{}`, `{"previous_note":"office-fixture","note":null}`, `{"previous_note":"office-fixture","note":"line\nbreak"}`, `{"previous_note":"office-fixture","note":"a","scopes":[]}`} {
		f.send(t, "PUT", path, bad, f.adminLogin, 400)
	}
	f.send(t, "PUT", path, update, f.adminLogin, 200)
	check("home-fixture")
	f.send(t, "PUT", path, `{"previous_note":"office-fixture","note":"stale"}`, f.adminLogin, 409)
	refresh := url.Values{"client_id": {f.client}, "grant_type": {"refresh_token"}, "refresh_token": {tokens.RefreshToken}}
	renewed := f.exchange(t, refresh)
	if _, err := f.service.Validate(t.Context(), renewed.AccessToken); err != nil {
		t.Fatal(err)
	}
	check("home-fixture")
	var count int
	var leak bool
	if err := f.db.QueryRow(`SELECT count(*) FILTER (WHERE action='mcp.grant.note'),bool_or(row_to_json(a)::text LIKE '%-fixture%') FROM audit_logs a`).Scan(&count, &leak); err != nil || leak || count != 1 {
		t.Fatal("unexpected grant note audit", err)
	}
	const clear = `{"previous_note":"home-fixture","note":""}`
	if _, err := f.db.Exec(`ALTER TABLE audit_logs ADD CONSTRAINT reject_note CHECK(action <> 'mcp.grant.note') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	f.send(t, "PUT", path, clear, f.adminLogin, 503)
	check("home-fixture")
	if _, err := f.db.Exec("ALTER TABLE audit_logs DROP CONSTRAINT reject_note"); err != nil {
		t.Fatal(err)
	}
	f.send(t, "PUT", path, clear, f.adminLogin, 200)
	check("")
	if err := f.service.RevokeGrant(t.Context(), f.admin, g.ID); err != nil {
		t.Fatal(err)
	}
	f.send(t, "PUT", path, update, f.adminLogin, 400)
}
