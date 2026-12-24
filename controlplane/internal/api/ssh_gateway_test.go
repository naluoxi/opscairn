package api

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"golang.org/x/crypto/ssh"
)

type gateFixture struct {
	*oauthFixture
	access   *authz.Service
	accounts *auth.Service
	gate     *sshgate.Service
	password string
}

func gatewayFixture(t *testing.T) *gateFixture {
	t.Helper()
	db := terminalTestDB(t)
	ids, err := idgen.New(811)
	if err != nil {
		t.Fatal(err)
	}
	accounts := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, accounts, ids)
	gate := sshgate.New(db, ids, accounts, access)
	router := gin.New()
	api := NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), accounts, access, false, time.Hour, true).WithSSHGateway(gate)
	if err := api.Register(router); err != nil {
		t.Fatal(err)
	}
	login := func(role string) (*auth.User, string, string) {
		u, pw, err := accounts.CreateUserWithRole(t.Context(), "gw-"+role, role)
		if err != nil {
			t.Fatal(err)
		}
		_, cookie, err := accounts.Authenticate(t.Context(), u.Username, pw)
		if err != nil {
			t.Fatal(err)
		}
		return u, cookie, pw
	}
	f := &gateFixture{oauthFixture: &oauthFixture{db: db, router: router}, access: access, accounts: accounts, gate: gate}
	f.admin, f.adminLogin, f.password = login("admin")
	f.member, f.memberLogin, _ = login("user")
	return f
}

func (f *gateFixture) challenge(t *testing.T, method, path string, input map[string]any) string {
	t.Helper()
	b, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := f.send(t, method, path, string(b), f.adminLogin, 403)
	var resp struct {
		Scope auth.StepUpScope `json:"scope"`
	}
	if json.Unmarshal(r.Body.Bytes(), &resp) != nil || resp.Scope.Target == "" {
		t.Fatal("missing step-up challenge")
	}
	ticket, err := f.accounts.VerifyStepUp(t.Context(), f.admin.ID, f.adminLogin, resp.Scope, auth.Reauthentication{Password: f.password})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func TestGatewayKeyManagement(t *testing.T) {
	f := gatewayFixture(t)
	path := "/api/ssh-gateway/keys"
	f.send(t, "GET", path, "", "", 401)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) + " discard-this-comment"
	add := map[string]any{"name": "notebook", "public_key": line}
	add["ticket"] = f.challenge(t, "POST", path, add)
	data, _ := json.Marshal(add)
	f.send(t, "POST", path, strings.Replace(string(data), "notebook", "other", 1), f.adminLogin, 400)
	r := f.send(t, "POST", path, string(data), f.adminLogin, 201)
	var saved sshgate.Key
	if json.Unmarshal(r.Body.Bytes(), &saved) != nil || saved.ID <= 0 || saved.Fingerprint != ssh.FingerprintSHA256(k) {
		t.Fatal("missing key")
	}
	f.send(t, "POST", path, string(data), f.adminLogin, 400)
	list := f.send(t, "GET", path, "", f.adminLogin, 200)
	if !strings.Contains(list.Body.String(), saved.Fingerprint) || strings.Contains(list.Body.String(), strings.Fields(line)[1]) {
		t.Fatal("invalid key metadata")
	}
	if strings.Contains(f.send(t, "GET", path, "", f.memberLogin, 200).Body.String(), saved.Fingerprint) {
		t.Fatal("key visible to another account")
	}
	revoke := fmt.Sprintf("%s/%d/revoke", path, saved.ID)
	input := map[string]any{"ticket": f.challenge(t, "POST", revoke, map[string]any{})}
	data, _ = json.Marshal(input)
	f.send(t, "POST", revoke, string(data), f.memberLogin, 400)
	f.send(t, "POST", revoke, string(data), f.adminLogin, 204)
	var events int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE starts_with(action,'ssh_gateway.key.') AND detail->>'public_fingerprint'=$1 AND detail::text NOT LIKE '%discard-this-comment%'`, saved.Fingerprint).Scan(&events); err != nil || events != 2 {
		t.Fatalf("key audit count %d: %v", events, err)
	}
}

func (f *gateFixture) setSSHAccess(t *testing.T, u *auth.User, enabled bool) {
	t.Helper()
	body := fmt.Sprintf(`{"role":%q,"enabled":true,"ssh_access_enabled":%t}`, u.Role, enabled)
	f.send(t, "PATCH", fmt.Sprintf("/api/users/%d", u.ID), body, f.adminLogin, 204)
}

func TestGatewayUsesTerminalRights(t *testing.T) {
	f := gatewayFixture(t)
	f.setSSHAccess(t, f.admin, true)
	f.setSSHAccess(t, f.member, true)
	ctx := t.Context()
	_, err := f.db.Exec(`INSERT INTO hosts(id,name) VALUES (111,'test');
 INSERT INTO agents(id,host_id,credential_hash) VALUES('a',111,'first');
 INSERT INTO credentials(id,kind,ciphertext) VALUES (1,'ssh_password','fixture');
 INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
 VALUES(123,111,'login','127.0.0.1',22,'remote',1,'pin','ssh-ed25519'),
 (124,111,'other','127.0.0.1',22,'other',1,'pin','ssh-ed25519')`)
	if err != nil {
		t.Fatal(err)
	}
	authorized := func(u *auth.User, want ...string) []sshgate.Target {
		t.Helper()
		targets, err := f.gate.Targets(ctx, u, 0)
		if err != nil || len(targets) != len(want) {
			t.Fatalf("authorized %d routes, want %d: %v", len(targets), len(want), err)
		}
		for i, route := range targets {
			if route.Login != u.Username+"+001+"+want[i] {
				t.Fatalf("unexpected login %s", route.Login)
			}
		}
		return targets
	}
	authorized(f.admin, "01", "02", "03")
	authorized(f.member)
	grant := authz.Grant{HostID: 111}
	set := func() {
		t.Helper()
		if err := f.access.SetHostGrant(ctx, f.admin, f.member.ID, grant, true); err != nil {
			t.Fatal(err)
		}
	}
	set()
	authorized(f.member)
	grant.SSHConnectionIDs = []idgen.ID{124}
	grant.SSHTerminal = true
	set()
	if target := authorized(f.member, "03")[0]; target.ConnectionID != 124 || target.RemoteUser != "other" {
		t.Fatal("wrong SSH identity")
	}
	grant.AgentTerminal = true
	set()
	before := authorized(f.member, "01", "03")
	if _, err = f.db.Exec(`UPDATE agents SET revoked_at=now() WHERE id='a'; INSERT INTO agents(id,host_id,credential_hash) VALUES('b',111,'second')`); err != nil {
		t.Fatal(err)
	}
	after := authorized(f.member, "01", "03")
	if f.gate.CheckTarget(ctx, f.member, before[0]) == nil || f.gate.CheckTarget(ctx, f.member, after[0]) != nil {
		t.Fatal("stale Agent binding")
	}
	grant = authz.Grant{HostID: 111, SSHConnectionIDs: []idgen.ID{}}
	set()
	for _, route := range after {
		if f.gate.CheckTarget(ctx, f.member, route) == nil {
			t.Fatal("access survived terminal permission removal")
		}
	}
	authorized(f.member)
}
