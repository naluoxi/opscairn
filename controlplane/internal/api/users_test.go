package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func TestMultiUserAssetAuthorization(t *testing.T) {
	f := newTerminalFixture(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ids, _ := idgen.New(995)
	manager := authz.NewService(f.db, f.auth, ids)
	admin, adminPassword, err := f.auth.CreateUserWithRole(ctx, "acl-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	sshService := sshaccess.NewService(f.db, ids, nil, manager, f.auth)
	NewServer(f.inv, time.Minute, f.hub, f.auth, manager, false, time.Hour, false).
		WithSSH(sshService).Register(r)
	server := httptest.NewServer(r)
	defer server.Close()
	request := func(cookie, method, path string, input any, status int) []byte {
		t.Helper()
		body, _ := json.Marshal(input)
		req, _ := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(body))
		req.Header.Set("Cookie", cookie)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got %d want %d (response withheld)", method, path, resp.StatusCode, status)
		}
		return data
	}
	login := func(name, password string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": name, "password": password})
		resp, err := http.Post(server.URL+"/api/auth/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || len(resp.Cookies()) == 0 {
			t.Fatal("login failed")
		}
		return resp.Cookies()[0].String()
	}
	adminCookie := login(admin.Username, adminPassword)
	const password = "test-password-asset-acl"
	var alice, bob authz.UserView
	if err := json.Unmarshal(request(adminCookie, "POST", "/api/users", map[string]string{"username": "alice", "role": "user", "password": password}, 201), &alice); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(request(adminCookie, "POST", "/api/users", map[string]string{"username": "bob", "role": "user", "password": password}, 201), &bob); err != nil {
		t.Fatal(err)
	}
	aliceCookie, bobCookie := login("alice", password), login("bob", password)
	host, err := f.inv.HostIDByAgent(ctx, f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	other := ids.NewID()
	if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES($1,'other-acl-asset')", other); err != nil {
		t.Fatal(err)
	}
	connection := insertGrantTestSSH(t, f.db, ids, host, "operator")
	foreign := insertGrantTestSSH(t, f.db, ids, other, "other")
	path := "/api/users/" + strconv.FormatInt(int64(alice.ID), 10)
	grants := func(agent, ssh bool) map[string]any {
		chosen := []idgen.ID{}
		if ssh {
			chosen = append(chosen, connection)
		}
		return map[string]any{"grants": []authz.Grant{{HostID: host, AgentTerminal: agent, SSHConnectionIDs: chosen}}}
	}
	request("", "GET", "/api/hosts", nil, 401)
	request(aliceCookie, "GET", "/api/users", nil, 403)
	request(aliceCookie, "POST", "/api/users", map[string]string{"username": "escalate", "role": "admin", "password": password}, 403)
	request(aliceCookie, "PUT", path+"/grants", grants(true, true), 403)
	if string(request(aliceCookie, "GET", "/api/hosts", nil, 200)) != "[]" {
		t.Fatal("new user can see assets")
	}
	request(adminCookie, "PUT", path+"/grants", grants(false, true), 204)
	// Only Alice sees this asset; Bob cannot inherit Alice's grant.
	var visible []struct {
		HostID idgen.ID `json:"host_id"`
		Agent  bool     `json:"can_agent_terminal"`
		SSH    bool     `json:"can_ssh_terminal"`
	}
	if err := json.Unmarshal(request(aliceCookie, "GET", "/api/hosts", nil, 200), &visible); err != nil {
		t.Fatal(err)
	}
	if len(visible) != 1 || visible[0].HostID != host || visible[0].Agent || !visible[0].SSH {
		t.Fatal("asset/action filtering incorrect")
	}
	if string(request(bobCookie, "GET", "/api/hosts", nil, 200)) != "[]" {
		t.Fatal("cross-user asset leak")
	}
	request(aliceCookie, "GET", "/api/ws/terminal?agent="+f.agentID, nil, 403)
	sshPath := "/api/hosts/" + strconv.FormatInt(int64(host), 10) + "/ssh-connections"
	newConnection := insertGrantTestSSH(t, f.db, ids, host, "administrator")
	var listed struct {
		Connections []sshaccess.Connection `json:"connections"`
	}
	if err := json.Unmarshal(request(aliceCookie, "GET", sshPath, nil, 200), &listed); err != nil || len(listed.Connections) != 1 || listed.Connections[0].ID != connection {
		t.Fatalf("SSH list must include only granted connections: %+v, %v", listed, err)
	}
	if allowed, err := manager.CanUseSSH(ctx, &auth.User{ID: alice.ID}, host, newConnection); err != nil || allowed {
		t.Fatalf("new SSH connection inherited a grant: %t, %v", allowed, err)
	}
	if _, err := sshService.ExecutionTarget(ctx, &auth.User{ID: alice.ID}, host, newConnection); !errors.Is(err, sshaccess.ErrDenied) {
		t.Fatalf("structured SSH target escaped connection grant: %v", err)
	}
	request(aliceCookie, "POST", fmt.Sprintf("%s/%d/status", sshPath, newConnection), nil, 403)
	request(adminCookie, "PUT", path+"/grants", map[string]any{"grants": []authz.Grant{{HostID: host, SSHConnectionIDs: []idgen.ID{foreign}}}}, 400)
	request(bobCookie, "GET", sshPath, nil, 403)
	request(aliceCookie, "POST", sshPath, map[string]string{}, 403)
	request(aliceCookie, "DELETE", sshPath+"/1", nil, 403)
	request(aliceCookie, "POST", sshPath+"/1/host-key", map[string]string{}, 403)
	// Desktop access is separate from SSH/Agent terminal access, and the
	// browser cannot use the VNC WebSocket as an arbitrary TCP dialer.
	vncConfig := fmt.Sprintf("/api/hosts/%d/vnc", host)
	vncSocket := fmt.Sprintf("/api/ws/vnc/%d", host)
	request(aliceCookie, "PUT", vncConfig, map[string]any{"address": "127.0.0.1", "port": 5901}, 403)
	request(adminCookie, "PUT", vncConfig, map[string]any{"address": "example.invalid", "port": 5901}, 400)
	request(adminCookie, "PUT", vncConfig, map[string]any{"address": "127.0.0.1", "port": 5901, "ssh_connection_id": connection, "agent_host_id": host}, 400)
	request(adminCookie, "PUT", vncConfig, map[string]any{"address": "127.0.0.1", "port": 5901}, 204)
	request(aliceCookie, "GET", vncSocket, nil, 403)
	request(adminCookie, "PUT", fmt.Sprintf("/api/hosts/%d/grants/%d", host, alice.ID),
		map[string]any{"visible": true, "ssh_connection_ids": []idgen.ID{connection}, "vnc_desktop": true}, 204)
	request(aliceCookie, "GET", vncSocket+"?port=22", nil, 400)
	request(aliceCookie, "GET", vncSocket+"?address=192.0.2.1", nil, 400)
	request(bobCookie, "GET", vncSocket, nil, 403)
	request(adminCookie, "DELETE", vncConfig, nil, 204)
	request(aliceCookie, "GET", vncSocket, nil, 403)
	// A missing/foreign host causes the entire replacement to roll back.
	request(adminCookie, "PUT", path+"/grants", map[string]any{"grants": []authz.Grant{{HostID: other}, {HostID: 1}}}, 404)
	got, err := manager.Grants(ctx, admin, alice.ID)
	if err != nil || len(got) != 1 || got[0].HostID != host {
		t.Fatal("invalid grant did not roll back")
	}
	request(adminCookie, "PUT", path+"/grants", map[string]any{"grants": []authz.Grant{{HostID: host}, {HostID: host}}}, 400)

	dial := func(cookie string) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/api/ws/terminal?agent="+f.agentID, &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{cookie}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ws.CloseNow() })
		if _, _, err := ws.Read(ctx); err != nil {
			t.Fatal("authorized Agent terminal failed", err)
		}
		return ws
	}
	closed := func(ws *websocket.Conn) {
		t.Helper()
		closeCtx, stop := context.WithTimeout(ctx, 6*time.Second)
		defer stop()
		if _, _, err := ws.Read(closeCtx); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("revocation did not close terminal", err)
		}
	}
	request(adminCookie, "PUT", path+"/grants", grants(true, false), 204)
	ws := dial(aliceCookie)
	request(adminCookie, "PUT", path+"/grants", grants(false, true), 204)
	closed(ws)
	// Grant expansion preserves access; database errors fail closed.
	sshCtx, release, err := manager.BeginSSHSession(ctx, &auth.User{ID: alice.ID}, host, connection, strings.Split(strings.Split(aliceCookie, ";")[0], "=")[1], func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	request(adminCookie, "PUT", path+"/grants", grants(true, true), 204)
	if sshCtx.Err() != nil {
		t.Fatal("grant expansion closed an authorized lease")
	}
	setConnections := func(chosen ...idgen.ID) {
		t.Helper()
		request(adminCookie, "PUT", fmt.Sprintf("/api/hosts/%d/grants/%d", host, alice.ID),
			map[string]any{"visible": true, "agent_terminal": true, "ssh_connection_ids": chosen}, 204)
	}
	setConnections(connection, newConnection)
	siblingCtx, releaseSibling, err := manager.BeginSSHSession(ctx, &auth.User{ID: alice.ID}, host, newConnection, strings.Split(strings.Split(aliceCookie, ";")[0], "=")[1], func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSibling()
	setConnections(newConnection)
	select {
	case <-sshCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("SSH permission revocation did not cancel lease")
	}
	if siblingCtx.Err() != nil {
		t.Fatal("revoking one SSH connection closed the sibling lease")
	}

	ws = dial(aliceCookie)
	const resetPassword = "changed-password-asset-acl"
	var challenge struct{ Scope auth.StepUpScope }
	raw := request(adminCookie, "POST", path+"/password", map[string]string{"password": resetPassword}, 403)
	if err := json.Unmarshal(raw, &challenge); err != nil || challenge.Scope.Operation != "user.password.reset" {
		t.Fatal("missing administrator password reset challenge", err)
	}
	var proof auth.Reauthentication
	raw = request(adminCookie, "POST", "/api/auth/security/step-up/verify", map[string]any{"scope": challenge.Scope, "password": adminPassword}, 200)
	if err := json.Unmarshal(raw, &proof); err != nil || proof.Ticket == "" {
		t.Fatal("missing administrator verification receipt", err)
	}
	request(adminCookie, "POST", path+"/password", map[string]string{"password": resetPassword, "ticket": proof.Ticket}, 204)
	closed(ws)
	request(aliceCookie, "GET", "/api/hosts", nil, 401)
	request("", "POST", "/api/auth/login", map[string]string{"username": "alice", "password": password}, 401)
	aliceCookie = login("alice", resetPassword)
	ws = dial(aliceCookie)
	request(adminCookie, "PATCH", path, map[string]any{"role": "user", "enabled": false}, 204)
	closed(ws)
	request(aliceCookie, "GET", "/api/hosts", nil, 401)
	request("", "POST", "/api/auth/login", map[string]string{"username": "alice", "password": resetPassword}, 401)
	request(adminCookie, "PATCH", path, map[string]any{"role": "user", "enabled": true}, 204)
	request(aliceCookie, "GET", "/api/hosts", nil, 401) // Re-enabling never revives old cookies.
	request(adminCookie, "PATCH", "/api/users/"+strconv.FormatInt(int64(admin.ID), 10), map[string]any{"role": "user", "enabled": true}, 409)
	request(adminCookie, "PATCH", "/api/users/"+strconv.FormatInt(int64(admin.ID), 10), map[string]any{"role": "admin", "enabled": false}, 409)

	// Audit failure must roll back both the user update and session revocation.
	if _, err := f.db.Exec("ALTER TABLE audit_logs RENAME TO audit_logs_unavailable"); err != nil {
		t.Fatal(err)
	}
	request(adminCookie, "PATCH", "/api/users/"+strconv.FormatInt(int64(bob.ID), 10), map[string]any{"role": "admin", "enabled": true}, 503)
	if _, err := f.db.Exec("ALTER TABLE audit_logs_unavailable RENAME TO audit_logs"); err != nil {
		t.Fatal(err)
	}
	var role string
	if err := f.db.QueryRow("SELECT role FROM users WHERE id=$1", bob.ID).Scan(&role); err != nil || role != "user" {
		t.Fatal("audit failure changed role", err)
	}
	assertSchemaUpToDate(t, f.db)
	t.Log("real PostgreSQL + HTTP/cookies + mTLS Agent stream: default deny, user/asset/action isolation, revocation, password reset, disable, last-admin guard and audit rollback passed; PTY simulated")
}

func insertGrantTestSSH(t *testing.T, db *sql.DB, ids *idgen.Generator, host idgen.ID, name string) idgen.ID {
	t.Helper()
	credential, connection := ids.NewID(), ids.NewID()
	if _, err := db.Exec("INSERT INTO credentials(id,kind,username,ciphertext) VALUES($1,'ssh_password',$2,'test'::bytea)", credential, name); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
VALUES($1,$2,$3,'127.0.0.1',22,$3,$4,'test','ssh-ed25519')`, connection, host, name, credential); err != nil {
		t.Fatal(err)
	}
	return connection
}

func TestRemoveUserPreservesIdentityAndRevokesSessions(t *testing.T) {
	f := newTerminalFixture(t, false)
	ctx := context.Background()
	ids, _ := idgen.New(994)
	manager := authz.NewService(f.db, f.auth, ids)
	admin, _, err := f.auth.CreateUserWithRole(ctx, "remove-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	target, password, err := f.auth.CreateUserWithRole(ctx, "remove-target", "user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := f.auth.Authenticate(ctx, target.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	var host idgen.ID
	if err := f.db.QueryRow("SELECT id FROM hosts WHERE name='terminal-security'").Scan(&host); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetHostGrant(ctx, admin, target.ID, authz.Grant{HostID: host, AgentTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	lease, release, err := manager.BeginSession(ctx, target, host, authz.AgentTerminal, token, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := f.db.Exec("ALTER TABLE audit_logs RENAME TO audit_logs_unavailable"); err != nil {
		t.Fatal(err)
	}
	removeErr := manager.RemoveUser(ctx, admin, target.ID)
	if _, err := f.db.Exec("ALTER TABLE audit_logs_unavailable RENAME TO audit_logs"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(removeErr, auth.ErrAuditUnavailable) {
		t.Fatalf("remove with unavailable audit = %v", removeErr)
	}
	if _, err := f.auth.InspectSession(ctx, token); err != nil {
		t.Fatalf("rollback did not preserve session: %v", err)
	}
	if lease.Err() != nil {
		t.Fatal("rollback cancelled the active lease", lease.Err())
	}
	if err := manager.RemoveUser(ctx, admin, target.ID); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(lease.Err(), context.Canceled) {
		t.Fatal("removal did not cancel the active lease", lease.Err())
	}
	var userRetained, allSessionsRevoked, removalAudited bool
	err = f.db.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM users WHERE id=$1 AND username=$2 AND NOT enabled AND removed_at IS NOT NULL),
		NOT EXISTS(SELECT 1 FROM sessions WHERE user_id=$1 AND revoked_at IS NULL),
		EXISTS(SELECT 1 FROM audit_logs WHERE action='user.remove' AND target=$1::bigint::text AND detail->>'user_name'=$2)`,
		target.ID, target.Username).Scan(&userRetained, &allSessionsRevoked, &removalAudited)
	if err != nil || !userRetained || !allSessionsRevoked || !removalAudited {
		t.Fatalf("identity retained=%t, sessions revoked=%t, removal audited=%t: %v", userRetained, allSessionsRevoked, removalAudited, err)
	}
	if err := manager.UpdateUser(ctx, admin, target.ID, "user", true, nil); !errors.Is(err, authz.ErrNotFound) {
		t.Fatalf("edit removed user = %v", err)
	}
	if err := manager.RemoveUser(ctx, admin, admin.ID); !errors.Is(err, authz.ErrRemoveSelf) {
		t.Fatalf("self-removal = %v", err)
	}
}

func TestConcurrentAdministratorsCannotRemoveEachOther(t *testing.T) {
	f := newTerminalFixture(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	firstIDGen, _ := idgen.New(992)
	secondIDGen, _ := idgen.New(993)
	firstManager := authz.NewService(f.db, f.auth, firstIDGen)
	secondManager := authz.NewService(f.db, f.auth, secondIDGen)
	first, _, err := f.auth.CreateUserWithRole(ctx, "remove-admin-one", "admin")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := f.auth.CreateUserWithRole(ctx, "remove-admin-two", "admin")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	start := make(chan struct{})
	go func() {
		<-start
		results <- firstManager.RemoveUser(ctx, first, second.ID)
	}()
	go func() {
		<-start
		results <- secondManager.RemoveUser(ctx, second, first.ID)
	}()
	close(start)
	a, b := <-results, <-results
	if !((a == nil && errors.Is(b, authz.ErrDenied)) || (b == nil && errors.Is(a, authz.ErrDenied))) {
		t.Fatalf("concurrent removals = %v, %v", a, b)
	}
	var remaining int
	if err := f.db.QueryRow("SELECT count(*) FROM users WHERE role='admin' AND enabled AND removed_at IS NULL").Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("active administrators = %d: %v", remaining, err)
	}
}
