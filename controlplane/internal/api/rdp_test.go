package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func newRDPFixture(t *testing.T, addresses ...string) (*selfPasswordFixture, *credential.Vault, idgen.ID, *Server) {
	t.Helper()
	db := terminalTestDB(t)
	ids, _ := idgen.New(962)
	audit := auth.NewService(db, time.Hour, 4, ids)
	manager := authz.NewService(db, audit, ids)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(key))
	clear(key)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	hub := agentapi.NewHub()
	serverAPI := NewServer(inventory.NewStore(db, ids), time.Minute, hub, audit, manager, false, time.Hour, false).WithVNCVault(vault).WithGateway(gateway.New(db, manager, audit, hub, nil))
	if len(addresses) != 0 {
		serverAPI.WithGuacd(addresses[0])
	}
	serverAPI.Register(router)
	server := httptest.NewUnstartedServer(router)
	if len(addresses) > 1 {
		listener, err := net.Listen("tcp4", addresses[1])
		if err != nil {
			t.Fatal("fixture listener unavailable")
		}
		server.Listener.Close()
		server.Listener = listener
	}
	server.Start()
	t.Cleanup(server.Close)
	host := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'RDP test asset')", host); err != nil {
		t.Fatal(err)
	}
	return &selfPasswordFixture{db: db, ids: ids, auth: audit, access: manager, server: server}, vault, host, serverAPI
}

func TestRDPConfigurationAndIndependentAuthorization(t *testing.T) {
	f, vault, host, _ := newRDPFixture(t)
	ctx := context.Background()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "rdp-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, memberPassword, _ := f.auth.CreateUser(ctx, "rdp-member")
	cookie := f.login(t, admin.Username, password, 200)
	memberCookie := f.login(t, member.Username, memberPassword, 200)
	path := "/api/hosts/" + fmt.Sprint(host) + "/rdp"
	const secret = "synthetic-rdp-only-password"
	input := map[string]any{"address": "127.0.0.1", "port": 3389, "username": "test-account", "domain": "test-machine",
		"certificate_sha256": "", "password": secret, "ssh_connection_id": "0", "agent_host_id": "0"}
	body, _ := json.Marshal(input)
	f.request(t, "PUT", path, body, memberCookie, f.server.URL, 403)
	f.request(t, "PUT", path, body, cookie, "https://invalid.example", 403)
	f.request(t, "PUT", path, body, cookie, f.server.URL, 204)
	_, response := f.request(t, "GET", path, nil, cookie, "", 200)
	if strings.Contains(string(response), secret) || strings.Contains(string(response), "ciphertext") {
		t.Fatal("configuration exposed a credential")
	}
	target, err := f.access.RDPTarget(ctx, host)
	if err != nil || target.CertificateSHA256 != "" || !target.HasPassword {
		t.Fatal("target not saved with normalized certificate")
	}
	plain, err := vault.Open(rdpPasswordAAD(host, target), target.Password)
	if err != nil || string(plain) != secret {
		t.Fatal("saved credential unavailable")
	}
	clear(plain)
	if _, err := vault.Open(rdpPasswordAAD(host+1, target), target.Password); err == nil {
		t.Fatal("credential accepted for another asset")
	}
	f.request(t, "GET", path, nil, memberCookie, "", 403)
	grantPath := "/api/hosts/" + fmt.Sprint(host) + "/grants/" + fmt.Sprint(member.ID)
	for _, enabled := range []bool{true, false} {
		input, _ := json.Marshal(map[string]any{"visible": true, "rdp_desktop": enabled})
		f.request(t, "PUT", grantPath, input, cookie, f.server.URL, 204)
		grants, err := f.access.Grants(ctx, admin, member.ID)
		if err != nil || len(grants) != 1 || grants[0].RDPDesktop != enabled {
			t.Fatal("single-asset HTTP RDP grant did not roundtrip")
		}
	}

	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host, AgentTerminal: true, SSHTerminal: true, VNCDesktop: true}, true); err != nil {
		t.Fatal(err)
	}
	if allowed, _ := f.access.CanPerformHost(ctx, member, host, authz.RDPDesktop); allowed {
		t.Fatal("other access implied RDP")
	}
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host, RDPDesktop: true}, true); err != nil {
		t.Fatal(err)
	}
	if allowed, _ := f.access.CanPerformHost(ctx, member, host, authz.RDPDesktop); !allowed {
		t.Fatal("explicit RDP grant not effective")
	}
	if allowed, _ := f.access.CanPerformHost(ctx, member, host, authz.AgentTerminal); allowed {
		t.Fatal("RDP implied Agent terminal")
	}
	lease, release, err := f.access.BeginSession(ctx, member, host, authz.RDPDesktop, memberCookie.Value, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lease.Done():
	case <-time.After(time.Second):
		t.Fatal("RDP revocation did not close admitted session")
	}
	delete(input, "password")
	input["username"] = "changed-account"
	body, _ = json.Marshal(input)
	f.request(t, "PUT", path, body, cookie, f.server.URL, 400)
	input["username"] = "test-account"
	input["drive_path"] = "/other-user"
	body, _ = json.Marshal(input)
	f.request(t, "PUT", path, body, cookie, f.server.URL, 400)
	delete(input, "drive_path")
	body, _ = json.Marshal(input)
	f.request(t, "PUT", path, body, cookie, f.server.URL, 204)
	assertSelfPasswordAuditSafe(t, f.db, secret, password, memberPassword)
	f.request(t, "DELETE", path, nil, cookie, f.server.URL, 204)
	if allowed, _ := f.access.CanPerformHost(ctx, admin, host, authz.RDPDesktop); allowed {
		t.Fatal("removed target still accessible")
	}
	input["password"] = secret
	for _, name := range []string{"operator desktop", "administrator desktop"} {
		input["name"], input["username"] = name, strings.Fields(name)[0]
		body, _ := json.Marshal(input)
		f.request(t, "POST", path, body, cookie, f.server.URL, 204)
	}
	desktops, err := f.access.DesktopConnections(ctx, admin, host)
	if err != nil || len(desktops) != 2 || desktops[0].ID == host || desktops[0].ID == desktops[1].ID {
		t.Fatalf("expected distinct named RDP connections: %+v, %v", desktops, err)
	}
	allow, deny := desktops[0].ID, desktops[1].ID
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host, RDPConnectionIDs: []idgen.ID{allow}}, true); err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", fmt.Sprintf("/api/hosts/%d/rdp-access/%d", host, allow), nil, memberCookie, "", 200)
	f.request(t, "GET", fmt.Sprintf("/api/hosts/%d/rdp-access/%d", host, deny), nil, memberCookie, "", 403)
	first, err := f.access.RDPTarget(ctx, host, allow)
	if err != nil {
		t.Fatal(err)
	}
	if unsealed, err := vault.Open(rdpPasswordAAD(allow, first), first.Password); err != nil || string(unsealed) != secret {
		t.Fatal("new password is not bound to its connection")
	}
	if _, err := vault.Open(rdpPasswordAAD(deny, first), first.Password); err == nil {
		t.Fatal("new password can be reused by another connection")
	}
	f.request(t, "DELETE", fmt.Sprintf("%s/%d", path, deny), nil, cookie, f.server.URL, 204)
	if visible, err := f.access.DesktopConnections(ctx, member, host); err != nil || len(visible) != 1 || visible[0].ID != allow {
		t.Fatalf("removing the second connection affected the first grant: %+v, %v", visible, err)
	}

}

func TestRDPBrowserOptionsCannotChooseTargetOrOwner(t *testing.T) {
	for _, raw := range []string{"hostname=127.0.0.1", "space=1&user_id=2", "space=1&space=0", "drive-path=/tmp", "space=true", "space=1;port=22"} {
		if _, err := rdpSpaceOption(raw); err == nil {
			t.Fatalf("accepted untrusted option %q", raw)
		}
	}
	for _, raw := range []string{"", "space=0", "space=1"} {
		if _, err := rdpSpaceOption(raw); err != nil {
			t.Fatal("rejected valid space option")
		}
	}
}
