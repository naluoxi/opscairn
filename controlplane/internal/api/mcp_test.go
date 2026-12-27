package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/mcpserver"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/registration"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

type mcpFixture struct {
	*oauthFixture
	ids       *idgen.Generator
	databases *dbworkspace.Service
	settings  *systemsettings.Service
	gateway   *gateFixture
}

func newMCPFixture(t *testing.T) *mcpFixture {
	t.Helper()
	f := newOAuthFixture(t)
	f.enable(t)
	ids, err := idgen.New(862)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(f.db, time.Hour, 4, ids)
	manager := authz.NewService(f.db, audit, ids)
	inv := inventory.NewStore(f.db, ids).WithManagement(manager, audit)
	hub := agentapi.NewHub()
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ssh := sshaccess.NewService(f.db, ids, vault, manager, audit)
	paths := gateway.New(f.db, manager, audit, hub, ssh.GatewayClient)
	ssh.WithGateway(paths)
	databases := dbworkspace.New(f.db, ids, vault, manager, audit).WithGateway(paths)
	t.Cleanup(databases.CloseTransactions)
	executions := operation.NewExecutionService(f.db, ids, vault, manager, audit, hub, ssh, databases)
	t.Cleanup(executions.Close)
	reads := operation.NewReadService(manager, audit, databases).WithDocker(inv, hub)
	alerts := monitoralerts.NewService(f.db, ids, manager, audit, nil).WithMetrics(inv)
	registry := aitools.New(inv, manager, databases, reads, time.Minute).WithAlerts(alerts)
	settings := systemsettings.New(f.db, audit).WithVault(vault)
	extensions := aichat.New(f.db, ids, vault, manager, audit).WithMemory(memory.New(f.db, ids, audit)).WithApprovalReview(settings).WithWebSearch()
	t.Cleanup(extensions.Close)
	gate := sshgate.New(f.db, ids, audit, manager)
	f.service.WithGrantRevocation(gate.GrantRevoked)
	handler, err := mcpserver.New(f.db, ids, mcpserver.Services{
		Audit: audit, Access: manager, Grants: f.service, Registry: registry,
		Executions: executions, Extensions: extensions, Gateway: gate,
		Registration: registration.New(f.db, manager, inv, ssh, databases),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.router = gin.New()
	if err := NewServer(inv, time.Minute, hub, audit, manager, false, time.Hour, true).WithOAuth(f.service).WithMCP(handler).WithSSHGateway(gate).Register(f.router); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec(`INSERT INTO hosts(id,name) VALUES(101,'fixture-a'),(102,'fixture-b');
 INSERT INTO agents(id,host_id,credential_hash,created_at) VALUES('fixture-agent',101,'ignored',now()-interval '1 hour');
 INSERT INTO monitor_alert_incidents(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at)
 VALUES(601,101,'fixture-a','fixture-agent','cpu',1,90,80,60,'active',now());
 INSERT INTO monitor_alert_events(id,incident_id,host_id,host_name,agent_id,kind,phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,sampled_at,occurred_at)
 VALUES(602,601,101,'fixture-a','fixture-agent','cpu','firing','threshold_exceeded',93,90,80,60,1,now(),now())`); err != nil {
		t.Fatal(err)
	}
	return &mcpFixture{f, ids, databases, settings, &gateFixture{oauthFixture: f, accounts: audit, access: manager, gate: gate}}
}

func (f *mcpFixture) issue(t *testing.T, actor *auth.User, scopes, hosts string) string {
	t.Helper()
	return f.issueWithDatabases(t, actor, scopes, hosts, "[]")
}

func (f *mcpFixture) issueWithDatabases(t *testing.T, actor *auth.User, scopes, hosts, databases string) string {
	t.Helper()
	id := f.ids.NewID()
	if _, err := f.db.Exec(`INSERT INTO mcp_grants(id,user_id,security_version,client_id,client_name,scopes,all_resources,host_ids,database_ids,issued_at,expires_at)
 SELECT $1,id,security_version,$3,'MCP fixture',$4,false,$5,$6,now(),now()+interval '1 day' FROM users WHERE id=$2`, id, actor.ID, f.client, scopes, hosts, databases); err != nil {
		t.Fatal(err)
	}
	token := secrets.RandomHex(32)
	if _, err := f.db.Exec("INSERT INTO mcp_oauth_tokens(token_hash,grant_id,kind,expires_at) VALUES($1,$2,'access',now()+interval '1 hour')", secrets.Hash(token), id); err != nil {
		t.Fatal(err)
	}
	return token
}

func (f *mcpFixture) post(t *testing.T, token, body string, edit func(*http.Request), status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", testResource, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("unexpected MCP HTTP status %d, want %d", w.Code, status)
	}
	if !strings.Contains(w.Result().Header.Get("Cache-Control"), "no-store") || w.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal("MCP response cached or session bound")
	}
	return w
}

type mcpReply struct {
	Error  *struct{ Code int }
	Result struct {
		Tools             []struct{ Name string }
		IsError           bool
		Content           []struct{ Text string }
		StructuredContent struct {
			WorkID string `json:"work_id"`
			Data   json.RawMessage
			Error  *struct {
				Code     string
				Reason   string `json:"reason_code"`
				Category string `json:"category"`
			}
		}
	}
}

func (f *mcpFixture) rpc(t *testing.T, token, name string, args map[string]any) mcpReply {
	t.Helper()
	method := "tools/call"
	params := map[string]any{"name": name, "arguments": args}
	if name == "" {
		method = "tools/list"
		params = map[string]any{}
	}
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	w := f.post(t, token, string(raw), nil, 200)
	var response mcpReply
	if err = json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if name != "" && response.Error == nil {
		if len(response.Result.Content) != 1 || !json.Valid([]byte(response.Result.Content[0].Text)) {
			t.Errorf("%s missing JSON text fallback", name)
		}
	}
	return response
}

func TestMCPTransportAuthorization(t *testing.T) {
	f := newMCPFixture(t)
	ctx := t.Context()
	const list = `{"jsonrpc":"2.0","method":"tools/list","id":1}`
	w := f.post(t, "", list, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.adminLogin})
		r.Header.Set("X-Forwarded-Host", "wrong.example.com")
	}, 401)
	if got := w.Header().Get("WWW-Authenticate"); got != `Bearer resource_metadata="`+testIssuer+`/.well-known/oauth-protected-resource/api/mcp"` {
		t.Fatal("missing or untrusted resource metadata")
	}
	token := f.exchange(t, f.grantCode(t))
	f.post(t, token.RefreshToken, list, nil, 401)
	f.post(t, token.AccessToken, list, func(r *http.Request) { r.Host = "wrong.example.com" }, 403)
	f.post(t, token.AccessToken, list, func(r *http.Request) {
		r.Header.Add("Origin", testIssuer)
		r.Header.Add("Origin", "https://wrong.example.com")
	}, 403)
	f.post(t, token.AccessToken, list, func(r *http.Request) { r.Header.Set("Origin", "null") }, 403)
	f.post(t, token.AccessToken, list, func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+token.AccessToken) }, 401)
	f.post(t, token.AccessToken, strings.Repeat("x", 130<<10), nil, 413)
	f.post(t, token.AccessToken, list, func(r *http.Request) { r.Header.Set("Origin", testIssuer) }, 200)
	g, err := f.service.Validate(ctx, token.AccessToken)
	if err != nil {
		t.Fatal("missing grant")
	}
	if err := f.service.RevokeGrant(ctx, f.admin, g.ID); err != nil {
		t.Fatal(err)
	}
	f.post(t, token.AccessToken, list, nil, 401)
	if _, err = f.db.Exec("UPDATE mcp_settings SET enabled=false"); err != nil {
		t.Fatal(err)
	}
	f.post(t, "", list, nil, 404)
}

func TestMCPMonitorAndAlertCalls(t *testing.T) {
	f := newMCPFixture(t)
	token := f.issue(t, f.admin, "monitor alerts", `["101"]`)
	list := f.rpc(t, token, "", nil)
	if len(list.Result.Tools) != 7 {
		t.Fatalf("expected seven read tools, got %d", len(list.Result.Tools))
	}
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"asset_list", map[string]any{}, "fixture-a"},
		{"asset_get_metrics", map[string]any{"host_id": "101"}, "agent_online"},
		{"asset_get_metric_history", map[string]any{"host_id": "101", "minutes": 30}, "101"},
		{"asset_smart_read", map[string]any{"host_id": "101"}, "101"},
		{"asset_smart_history", map[string]any{"host_id": "101", "device_id": strings.Repeat("b", 64), "minutes": 30}, "stored_history"},
		{"asset_docker_read", map[string]any{"host_id": "101"}, "agent_offline"},
		{"alert_get_context", map[string]any{"event_id": "602"}, "threshold_exceeded"},
	}
	handle := ""
	for _, tc := range cases {
		if handle != "" {
			tc.args["work_id"] = handle
		}
		reply := f.rpc(t, token, tc.name, tc.args)
		out := reply.Result.StructuredContent
		if reply.Error != nil || reply.Result.IsError || !bytes.Contains(out.Data, []byte(tc.want)) || bytes.Contains(out.Data, []byte("fixture-b")) || len(out.WorkID) != 48 || handle != "" && out.WorkID != handle {
			t.Errorf("unexpected %s response (protocol error %v, tool error %v)", tc.name, reply.Error, out.Error)
		}
		handle = out.WorkID
		invalid := f.rpc(t, token, tc.name, map[string]any{"reason": "must-not-be-logged"})
		if !invalid.Result.IsError || invalid.Result.StructuredContent.Error == nil || invalid.Result.StructuredContent.Error.Code != "invalid_arguments" {
			t.Errorf("%s accepted unknown input", tc.name)
		}
	}
	other := f.issue(t, f.admin, "monitor", `["101"]`)
	if !f.rpc(t, other, "asset_list", map[string]any{"work_id": handle}).Result.IsError {
		t.Fatal("workspace crossed grants")
	}
	if !f.rpc(t, token, "asset_get_metrics", map[string]any{"host_id": "102"}).Result.IsError {
		t.Fatal("unselected host visible")
	}
	for _, name := range []string{"personal_request_access", "personal_read_file", "personal_copy_list", "personal_copy_file", "asset_request_private_input", "execution_open_session", "list_assets", "alert_get_context"} {
		if f.rpc(t, other, name, map[string]any{}).Error == nil {
			t.Errorf("unexpected dispatch of %s", name)
		}
	}
	var total, leaks int
	if err := f.db.QueryRow(`SELECT count(*),count(*) FILTER(WHERE detail::text LIKE '%must-not-be-logged%' OR strpos(detail::text,$1)>0 OR strpos(detail::text,$2)>0 OR detail::text LIKE '%fixture-a%') FROM audit_logs WHERE action LIKE 'mcp.tool.%'`, handle, token).Scan(&total, &leaks); err != nil || total < 14 || leaks != 0 {
		t.Fatalf("unexpected audit count %d, disclosures %d, error %v", total, leaks, err)
	}
}

func TestMCPRechecksLivePermissions(t *testing.T) {
	f := newMCPFixture(t)
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id) VALUES($1,101)", f.member.ID); err != nil {
		t.Fatal(err)
	}
	token := f.issue(t, f.member, "monitor", `["101","102"]`)
	got := f.rpc(t, token, "", nil)
	if len(got.Result.Tools) != 5 {
		t.Fatal("unexpected member access")
	}
	body := f.rpc(t, token, "asset_list", map[string]any{}).Result.StructuredContent
	if !bytes.Contains(body.Data, []byte("fixture-a")) || bytes.Contains(body.Data, []byte("fixture-b")) || bytes.Contains(body.Data, []byte("docker")) {
		t.Fatal("asset list did not intersect live ACL")
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE user_id=$1", f.member.ID); err != nil {
		t.Fatal(err)
	}
	if reply := f.rpc(t, token, "asset_get_metrics", map[string]any{"host_id": "101", "work_id": body.WorkID}); reply.Error == nil {
		t.Fatal("disabled tool still dispatched")
	}
	if result := f.rpc(t, token, "asset_list", map[string]any{"work_id": body.WorkID}).Result.StructuredContent; bytes.Contains(result.Data, []byte("fixture-a")) {
		t.Fatal("stale work leaked removed host")
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", f.member.ID); err != nil {
		t.Fatal(err)
	}
	f.post(t, token, `{"jsonrpc":"2.0","method":"tools/list","id":1}`, nil, 401)
}
