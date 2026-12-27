package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"golang.org/x/crypto/ssh"
)

func TestMCPRegistrationDelegation(t *testing.T) {
	f := newMCPFixture(t)
	ctx := t.Context()
	const scopes = "assets.create database.create credentials.manage"
	const create = `"scopes":["assets.create","database.create","credentials.manage"],"all_resources":false,"host_ids":[],"database_ids":[]`
	for _, scope := range strings.Fields(scopes) {
		if slices.Contains(oauth.ScopesFor(f.member), scope) || !slices.Contains(oauth.ScopesFor(f.admin), scope) {
			t.Fatalf("wrong consent audience for %s", scope)
		}
	}
	// An advisory scope hint cannot grant rights, even with a forged
	// request to the Panel's consent or permission editor.
	memberHandle, memberParams := f.authorizeAs(t, f.member, f.memberLogin, scopes)
	for _, scope := range strings.Fields(scopes) {
		f.decide(t, memberHandle, `"allow":true,"all_resources":true,"scopes":["`+scope+`"],`+expiryField(7), f.memberLogin, 403)
	}
	memberApproval := f.decide(t, memberHandle, `"allow":true,`+monitorAll+`,`+expiryField(7), f.memberLogin, 200)
	memberParams.Set("code", memberApproval.Get("code"))
	memberToken := f.exchange(t, memberParams)
	memberGrant, err := f.service.Validate(ctx, memberToken.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	memberPath := fmt.Sprintf("/api/oauth/grants/%d/permissions", memberGrant.ID)
	f.send(t, "PUT", memberPath, permissionEdit(monitorAll, create), f.memberLogin, 403)
	grants := f.send(t, "GET", "/api/oauth/grants", "", f.memberLogin, 200)
	for _, scope := range strings.Fields(scopes) {
		if bytes.Contains(grants.Body.Bytes(), []byte(scope)) {
			t.Fatal("admin scope exposed in permission editor")
		}
	}
	handle, params := f.authorize(t)
	approved := f.decide(t, handle, `"allow":true,`+create+`,`+expiryField(7), f.adminLogin, 200)
	params.Set("code", approved.Get("code"))
	token := f.exchangeScope(t, params, scopes).AccessToken
	grant, err := f.service.Validate(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if grant.AllResources || grant.AllowsHost(101) {
		t.Fatal("resource-less creation expanded existing access")
	}
	verify := func(token string, want ...string) {
		t.Helper()
		reply := f.rpc(t, token, "", nil)
		var got []string
		for _, item := range reply.Result.Tools {
			got = append(got, item.Name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if reply.Error != nil || !slices.Equal(got, want) {
			t.Fatalf("tools %v, want %v", got, want)
		}
	}
	standalone := []string{"asset_create", "database_list_drivers", "database_install_driver", "database_create_connection", "credential_generate_ssh_key", "credential_list", "credential_get_public_key"}
	verify(token, standalone...)
	f.reject(t, token, "asset_add_ssh_connection", map[string]any{"host_id": "101"})
	path := fmt.Sprintf("/api/oauth/grants/%d/permissions", grant.ID)
	f.send(t, "PUT", path, permissionEdit(create, monitorAll), f.adminLogin, 200)
	for _, name := range standalone {
		if f.rpc(t, token, name, map[string]any{}).Error == nil {
			t.Fatalf("%s survived permission edit", name)
		}
	}
	f.send(t, "PUT", path, permissionEdit(monitorAll, create), f.adminLogin, 200)
	verify(token, standalone...)
	if _, err := f.db.Exec("UPDATE users SET role='user' WHERE id=$1", f.admin.ID); err != nil {
		t.Fatal(err)
	}
	verify(token)
	if f.rpc(t, token, "credential_list", map[string]any{}).Error == nil {
		t.Fatal("stale admin grant usable after demotion")
	}
	if _, err := f.service.UpdateGrantPermissions(ctx, f.admin, grant.ID, grant.Permissions(), grant.Permissions()); err == nil {
		t.Fatal("trusted stale administrator during permission update")
	}
}

func TestMCPRegistrationTargetDiscovery(t *testing.T) {
	f := newMCPFixture(t)
	for _, scope := range []string{"assets.create", "database.create"} {
		token := f.issue(t, f.admin, scope, `["101"]`)
		data, work := f.invoke(t, token, "asset_list", map[string]any{})
		if !bytes.Contains(data, []byte("fixture-a")) || bytes.Contains(data, []byte("fixture-b")) || bytes.Contains(data, []byte("smart")) {
			t.Fatal("registration inventory not limited to minimal authorized hosts")
		}
		f.invoke(t, token, "asset_list_execution_targets", map[string]any{"work_id": work, "host_id": "101"})
		f.reject(t, token, "asset_list_execution_targets", map[string]any{"work_id": work, "host_id": "102"})
		for _, name := range []string{"asset_execute_shell", "asset_read_file", "database_query_sql", "credential_list"} {
			if f.rpc(t, token, name, map[string]any{}).Error == nil {
				t.Errorf("%s exposed %s", scope, name)
			}
		}
	}
}

func TestMCPRegistrationHostAndCredentials(t *testing.T) {
	f := newMCPFixture(t)
	token := f.issue(t, f.admin, "assets.create", `["101"]`)
	data, work := f.invoke(t, token, "asset_create", map[string]any{"name": "registered-host", "address": "127.0.0.1", "description": "registered through MCP"})
	var host struct {
		ID string `json:"host_id"`
	}
	if json.Unmarshal(data, &host) != nil || host.ID == "" {
		t.Fatal("missing creation receipt")
	}
	var description string
	if err := f.db.QueryRow("SELECT description FROM hosts WHERE id=$1", host.ID).Scan(&description); err != nil || description != "registered through MCP" {
		t.Fatal("host description missing")
	}
	inventory, _ := f.invoke(t, token, "asset_list", map[string]any{"work_id": work})
	if bytes.Contains(inventory, []byte("registered-host")) {
		t.Fatal("new host added to limited grant")
	}
	port, _, _ := statusSSHServer(t)
	args := map[string]any{"name": "password-login", "host_id": host.ID, "address": "127.0.0.1", "port": port, "username": "tester", "password": "isolated-test", "work_id": work}
	f.reject(t, token, "asset_add_ssh_connection", args)
	args["host_id"] = "101"
	args["gateway"] = map[string]any{"agent_host_id": "102"}
	f.reject(t, token, "asset_add_ssh_connection", args)
	delete(args, "gateway")
	args["private_key"] = "never-send-a-private-key"
	invalid := f.rpc(t, token, "asset_add_ssh_connection", args)
	if !invalid.Result.IsError || len(invalid.Result.Content) != 1 || strings.Contains(invalid.Result.Content[0].Text, "never-send-a-private-key") || strings.Contains(invalid.Result.Content[0].Text, "isolated-test") {
		t.Fatal("private key accepted or input echoed")
	}
	delete(args, "private_key")
	connection, _ := f.invoke(t, token, "asset_add_ssh_connection", args)
	if !bytes.Contains(connection, []byte(`"test_status":"passed"`)) || bytes.Contains(connection, []byte("isolated-test")) {
		t.Fatal("missing successful SSH authentication or secret in receipt")
	}
	var passwordID string
	if err := f.db.QueryRow(`SELECT k.id FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id
        WHERE c.host_id=101 AND c.name='password-login' AND k.shared AND k.kind='ssh_password'`).Scan(&passwordID); err != nil {
		t.Fatal(err)
	}

	credentials := f.issue(t, f.admin, "credentials.manage", `[]`)
	generated, keyWork := f.invoke(t, credentials, "credential_generate_ssh_key", map[string]any{"name": "fixture-key", "username": "tester"})
	var key struct {
		ID          string `json:"credential_id"`
		Public      string `json:"public_key"`
		Fingerprint string
	}
	if json.Unmarshal(generated, &key) != nil || key.ID == "" || !strings.HasPrefix(key.Public, "ssh-ed25519 ") || key.Fingerprint == "" {
		t.Fatal("missing generated public key or fingerprint")
	}
	meta, _ := f.invoke(t, credentials, "credential_list", map[string]any{"work_id": keyWork})
	public, _ := f.invoke(t, credentials, "credential_get_public_key", map[string]any{"credential_id": key.ID, "work_id": keyWork})
	if !bytes.Contains(meta, []byte(key.ID)) || !bytes.Contains(public, []byte(key.Fingerprint)) {
		t.Fatal("credential metadata missing")
	}
	for _, payload := range [][]byte{meta, generated, public} {
		if bytes.Contains(payload, []byte("isolated-test")) || bytes.Contains(payload, []byte("PRIVATE KEY")) || bytes.Contains(payload, []byte("ciphertext")) {
			t.Fatal("credential secret returned")
		}
	}
	f.reject(t, credentials, "credential_get_public_key", map[string]any{"credential_id": passwordID})

	combined := f.issue(t, f.admin, "assets.create credentials.manage", `["101"]`)
	sshPort, _ := forwardingSSHServer(t)
	byKey := map[string]any{"name": "key-login", "host_id": "101", "address": "127.0.0.1", "port": sshPort, "credential_id": key.ID}
	f.reject(t, token, "asset_add_ssh_connection", byKey)
	f.reject(t, credentials, "asset_add_ssh_connection", byKey)
	byKey["username"] = "tester"
	f.reject(t, combined, "asset_add_ssh_connection", byKey)
	delete(byKey, "username")
	byKey["credential_id"] = passwordID
	f.reject(t, combined, "asset_add_ssh_connection", byKey)
	byKey["credential_id"] = key.ID
	saved, _ := f.invoke(t, combined, "asset_add_ssh_connection", byKey)
	var gateway struct {
		ID string `json:"connection_id"`
	}
	if json.Unmarshal(saved, &gateway) != nil || gateway.ID == "" {
		t.Fatal("no SSH gateway receipt")
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM ssh_connections WHERE host_id=101 AND credential_id=$1 AND username='tester'", key.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("wrong SSH credential linkage")
	}
	// A gateway references another host. Register through the same route
	// first without that host, then with both endpoints explicitly selected.
	args["host_id"], args["gateway"] = "102", map[string]any{"ssh_connection_id": gateway.ID}
	delete(args, "work_id")
	f.reject(t, f.issue(t, f.admin, "assets.create", `["102"]`), "asset_add_ssh_connection", args)
	via, _ := f.invoke(t, f.issue(t, f.admin, "assets.create", `["101","102"]`), "asset_add_ssh_connection", args)
	if !bytes.Contains(via, []byte(`"test_status":"passed"`)) {
		t.Fatal("authorized gateway failed")
	}
	assertRegistrationAudit(t, f, "isolated-test")
}

func TestMCPRegistrationDatabase(t *testing.T) {
	f := newMCPFixture(t)
	store, err := jdbcworker.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.databases.WithJDBCDrivers(store)
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil {
		t.Fatal("unavailable test database")
	}
	token := f.issue(t, f.admin, "database.create", `[]`)
	drivers, work := f.invoke(t, token, "database_list_drivers", map[string]any{"engine": "postgres"})
	if !bytes.Contains(drivers, []byte("postgres")) || bytes.Contains(drivers, []byte("oracle")) {
		t.Fatal("driver filter failed")
	}
	f.reject(t, token, "database_install_driver", map[string]any{"driver_id": "outside-the-catalog", "work_id": work})
	args := map[string]any{"work_id": work, "name": "mcp-managed", "engine": "postgres", "address": cfg.Host, "port": int(cfg.Port), "username": cfg.User,
		"database": cfg.Database, "tls_mode": "disable", "jdbc_driver_id": "builtin"}
	f.reject(t, token, "database_create_connection", args)
	args["password"] = "disposable-connection-test"
	if cfg.Password != "" {
		args["password"] = cfg.Password
	}
	args["gateway"] = map[string]any{"agent_host_id": "101"}
	f.reject(t, token, "database_create_connection", args)
	delete(args, "gateway")
	data, _ := f.invoke(t, token, "database_create_connection", args)
	var receipt struct {
		ID   string `json:"database_id"`
		Test string `json:"test_status"`
	}
	if json.Unmarshal(data, &receipt) != nil || receipt.ID == "" || receipt.Test != "passed" || bytes.Contains(data, []byte(`"password"`)) {
		t.Fatal("database creation receipt incorrect")
	}
	f.reject(t, token, "database_query_sql", map[string]any{"database_id": receipt.ID, "sql": "SELECT 1", "work_id": work})
	// Saving and probing are independent. A failed login must still
	// return a receipt, never the submitted password or a second record.
	const secret = "mcp-registration-invalid-test-password"
	args["name"], args["database"], args["password"] = "mcp-absent", "mcp_registration_missing", secret
	failed, _ := f.invoke(t, token, "database_create_connection", args)
	if !bytes.Contains(failed, []byte(`"test_status":"failed"`)) || bytes.Contains(failed, []byte(secret)) {
		t.Fatal("wrong failed probe receipt")
	}
	retry := f.rpc(t, token, "database_create_connection", args)
	if duplicate := retry.Result.StructuredContent.Error; duplicate == nil || duplicate.Code != "already_exists" {
		t.Fatal("duplicate database registration was not rejected")
	}
	assertRegistrationAudit(t, f, secret)
}

func assertRegistrationAudit(t *testing.T, f *mcpFixture, secret string) {
	t.Helper()
	var ok bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_logs WHERE action='mcp.tool.finish') AND
        NOT EXISTS(SELECT 1 FROM audit_logs a WHERE strpos(a::text,$1)>0) AND
        NOT EXISTS(SELECT 1 FROM mcp_tool_calls c WHERE strpos(c::text,$1)>0)`, secret).Scan(&ok); err != nil || !ok {
		t.Fatal("missing audit or exposed credential in tool history")
	}
}

// The host-key handshake can outlive a permission edit. Finish the probe
// after removing credential access, while retaining the same host and tool.
func TestMCPRegistrationScopeChangeDuringProbe(t *testing.T) {
	f := newMCPFixture(t)
	token := f.issue(t, f.admin, "assets.create credentials.manage", `["101"]`)
	grant, err := f.service.Validate(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	generated, _ := f.invoke(t, token, "credential_generate_ssh_key", map[string]any{"name": "scoped-key", "username": "tester"})
	var key struct {
		ID string `json:"credential_id"`
	}
	if json.Unmarshal(generated, &key) != nil || key.ID == "" {
		t.Fatal("missing credential ID")
	}

	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	edited := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			edited <- err
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		next := grant.Permissions()
		next.Scopes = []string{"assets.create"}
		_, err = f.service.UpdateGrantPermissions(t.Context(), f.admin, grant.ID, grant.Permissions(), next)
		edited <- err
		// The probe ends at host identity verification, before user auth.
		_, _, _, _ = ssh.NewServerConn(conn, cfg)
	}()
	reply := f.rpc(t, token, "asset_add_ssh_connection", map[string]any{"host_id": "101", "name": "in-flight", "address": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port, "credential_id": key.ID})
	listener.Close()
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	if e := reply.Result.StructuredContent.Error; e == nil || e.Code != "access_denied" {
		t.Fatal("credential scope change missed during probe")
	}
	var blocked bool
	if err := f.db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM ssh_connections WHERE credential_id=$1)
        AND EXISTS(SELECT 1 FROM mcp_tool_calls WHERE tool='asset_add_ssh_connection' AND status='denied')`, key.ID).Scan(&blocked); err != nil || !blocked {
		t.Fatal("write not denied after losing credential scope")
	}
}
