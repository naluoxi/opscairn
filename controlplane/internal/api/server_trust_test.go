package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/servertrust"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func TestRDPCertificateTOFUAndAdministratorConfirmation(t *testing.T) {
	wire := newRDPWireFixture(t)
	f, _, host, _ := newRDPFixture(t, wire.address)
	ctx := context.Background()
	admin, password, _ := f.auth.CreateUserWithRole(ctx, "trust-admin", "admin")
	member, memberPassword, _ := f.auth.CreateUser(ctx, "trust-member")
	adminCookie := f.login(t, admin.Username, password, 200)
	memberCookie := f.login(t, member.Username, memberPassword, 200)
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host, RDPDesktop: true}, true); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	a, pinA := rdpTestIdentity(t)
	b, pinB := rdpTestIdentity(t)
	c, _ := rdpTestIdentity(t)
	var current atomic.Pointer[tls.Config]
	current.Store(a)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveRDPCertificate(conn, current.Load())
		}
	}()
	path := fmt.Sprintf("/api/hosts/%d/rdp", host)
	input, _ := json.Marshal(map[string]any{"address": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port, "username": "test-account", "password": "synthetic-only"})
	f.request(t, "PUT", path, input, adminCookie, f.server.URL, 204)
	target, _ := f.access.RDPTarget(ctx, host)
	if target.CertificateSHA256 != "" {
		t.Fatal("configuration save trusted an unobserved certificate")
	}
	ws, _ := dialRDPFixture(t, f, fmt.Sprint(host), memberCookie)
	ws.CloseNow()
	target, _ = f.access.RDPTarget(ctx, host)
	if target.CertificateSHA256 != pinA {
		t.Fatal("first connection did not persist observed certificate")
	}
	ws, _ = dialRDPFixture(t, f, fmt.Sprint(host), memberCookie)
	ws.CloseNow()
	current.Store(b)
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ws, _, err = websocket.Dial(check, strings.Replace(f.server.URL, "http:", "ws:", 1)+fmt.Sprintf("/api/ws/rdp/%d?space=0", host), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {f.server.URL}, "Cookie": {memberCookie.String()}}, Subprotocols: []string{"guacamole"}})
	if err != nil {
		t.Fatal(err)
	}
	_, frame, err := ws.Read(check)
	ws.CloseNow()
	if err != nil || !strings.Contains(string(frame), "opscairn-certificate-changed") {
		t.Fatal("changed identity was not rejected before RDP startup")
	}
	f.request(t, "POST", path+"/certificate-review", nil, memberCookie, f.server.URL, 403)
	f.request(t, "POST", path+"/certificate", []byte(`{"token":"forged"}`), memberCookie, f.server.URL, 403)
	_, raw := f.request(t, "POST", path+"/certificate-review", nil, adminCookie, f.server.URL, 200)
	var review servertrust.Review
	if json.Unmarshal(raw, &review) != nil || review.Previous != pinA || review.Observed != pinB {
		t.Fatal("review did not show exact old and observed identities")
	}
	confirm, _ := json.Marshal(map[string]string{"token": review.Token})
	current.Store(c)
	f.request(t, "POST", path+"/certificate", confirm, adminCookie, f.server.URL, 409)
	current.Store(b)
	var group sync.WaitGroup
	statuses := make(chan int, 2)
	for i := 0; i < 2; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			req, _ := http.NewRequest("POST", f.server.URL+path+"/certificate", strings.NewReader(string(confirm)))
			req.Header.Set("Cookie", adminCookie.String())
			req.Header.Set("Origin", f.server.URL)
			req.Header.Set("Content-Type", "application/json")
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				statuses <- 0
				return
			}
			defer response.Body.Close()
			statuses <- response.StatusCode
		}()
	}
	group.Wait()
	first, second := <-statuses, <-statuses
	if !((first == 204 && second == 409) || (first == 409 && second == 204)) {
		t.Fatalf("confirmation race accepted an obsolete review: %d %d", first, second)
	}
	var denied, failed int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor=$1 AND action='authz.denied' AND detail->>'outcome'='denied'`, member.Username).Scan(&denied); err != nil || denied < 2 {
		t.Fatal("ordinary-user certificate confirmation denials were not audited", err)
	}
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='rdp.certificate.update' AND detail->>'outcome'='failed'`).Scan(&failed); err != nil || failed < 2 {
		t.Fatal("changed/competing confirmations were not audited", err)
	}
	ws, _ = dialRDPFixture(t, f, fmt.Sprint(host), memberCookie)
	ws.CloseNow()
	// Saving ordinary configuration is never an identity-update shortcut.
	var changed map[string]any
	_ = json.Unmarshal(input, &changed)
	changed["certificate_sha256"] = pinA
	body, _ := json.Marshal(changed)
	f.request(t, "PUT", path, body, adminCookie, f.server.URL, 400)
	// Concurrent first observations of different identities have one winner.
	if _, err := f.db.Exec("UPDATE rdp_desktops SET certificate_sha256='' WHERE host_id=$1", host); err != nil {
		t.Fatal(err)
	}
	target, _ = f.access.RDPTarget(ctx, host)
	results := make(chan error, 2)
	for _, pin := range []string{pinA, pinB} {
		go func(pin string) {
			_, err := f.access.TrustRDPCertificate(ctx, member, host, target, pin, nil)
			results <- err
		}(pin)
	}
	errA, errB := <-results, <-results
	if (errA == nil) == (errB == nil) {
		t.Fatal("racing first identities overwrote each other")
	}
}

func TestIdentityGatewayRevisionAndPinRetention(t *testing.T) {
	f, vault, host, _ := newRDPFixture(t)
	ctx := context.Background()
	admin, _, _ := f.auth.CreateUserWithRole(ctx, "route-trust-admin", "admin")
	service := sshaccess.NewService(f.db, f.ids, vault, f.access, f.auth)
	routes := gateway.New(f.db, f.access, f.auth, nil, nil)
	service.WithGateway(routes)
	port, key := sshIdentityServer(t)
	credential, err := service.CreateCredential(ctx, admin, sshaccess.CredentialInput{Name: "synthetic", Username: "test", Kind: "ssh_password", Password: "synthetic-only"})
	if err != nil {
		t.Fatal(err)
	}
	input := sshaccess.CreateRequest{Name: "route-source", Address: "127.0.0.1", Port: port, CredentialID: credential.ID}
	source, err := service.Create(ctx, admin, host, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Name = "route-target"
	target, err := service.Create(ctx, admin, host, input)
	if err != nil {
		t.Fatal(err)
	}
	wrong := "SHA256:" + strings.Repeat("A", 43)
	if _, err := f.db.Exec("UPDATE ssh_connections SET host_key_sha256=$1 WHERE id=$2", wrong, target.ID); err != nil {
		t.Fatal(err)
	}
	input.Gateway = gateway.Path{SSH: source.ID}
	saved, err := service.Update(ctx, admin, host, target.ID, input)
	if err != nil || saved.HostKeySHA256 != wrong {
		t.Fatal("changing only the SSH route silently re-trusted the endpoint", err)
	}
	var revision string
	if err := f.db.QueryRow("SELECT trust_version::text FROM ssh_connections WHERE id=$1", target.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	route, err := servertrust.Route(ctx, f.db, int64(source.ID), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	review, err := servertrust.Seal(vault, fmt.Sprintf("ssh:%d:%d:%d", admin.ID, host, target.ID), servertrust.Review{
		Address: input.Address, Port: input.Port, Previous: wrong, Observed: key.SHA256, Algorithm: key.Algorithm, Revision: revision, Route: route,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE ssh_connections SET trust_version=gen_random_uuid() WHERE id=$1", source.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.UpdateHostKey(ctx, admin, host, target.ID, wrong, key, review.Token); err == nil {
		t.Fatal("SSH confirmation survived a referenced gateway revision change")
	}
	rdp := authz.RDPTarget{Address: "127.0.0.1", Port: 3389, Username: "test", CertificateSHA256: strings.Repeat("ab", 32)}
	if err := f.access.SetRDPTarget(ctx, admin, host, &rdp, vault.Seal(rdpPasswordAAD(host, rdp), []byte("synthetic-only"))); err != nil {
		t.Fatal(err)
	}
	rdp.SSHGatewayID = source.ID
	if err := f.access.SetRDPTarget(ctx, admin, host, &rdp, nil); err != nil {
		t.Fatal(err)
	}
	rdp, _ = f.access.RDPTarget(ctx, host)
	if rdp.CertificateSHA256 != strings.Repeat("ab", 32) {
		t.Fatal("changing only the RDP route cleared its certificate")
	}
	route, _ = f.access.RDPTrustRoute(ctx, host, rdp.Version)
	review = servertrust.Review{Address: rdp.Address, Port: rdp.Port, Previous: rdp.CertificateSHA256, Observed: strings.Repeat("cd", 32), Revision: rdp.Version, Route: route, Expires: time.Now().Add(time.Minute)}
	if _, err := f.db.Exec("UPDATE ssh_connections SET trust_version=gen_random_uuid() WHERE id=$1", source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.access.TrustRDPCertificate(ctx, admin, host, rdp, review.Observed, &review); err == nil {
		t.Fatal("RDP confirmation survived a referenced gateway revision change")
	}
}

func TestSSHIdentityReviewRequiresCurrentAdministratorAndRevision(t *testing.T) {
	f, vault, host, api := newRDPFixture(t)
	service := sshaccess.NewService(f.db, f.ids, vault, f.access, f.auth)
	api.WithSSH(service)
	ctx := context.Background()
	admin, password, _ := f.auth.CreateUserWithRole(ctx, "ssh-trust-admin", "admin")
	member, memberPassword, _ := f.auth.CreateUser(ctx, "ssh-trust-member")
	adminCookie := f.login(t, admin.Username, password, 200)
	memberCookie := f.login(t, member.Username, memberPassword, 200)
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host, SSHTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	port, key := sshIdentityServer(t)
	connection, err := service.Create(ctx, admin, host, sshaccess.CreateRequest{Name: "identity-test", Address: "127.0.0.1", Port: port, Username: "test", AuthType: "ssh_password", Password: "synthetic-only"})
	if err != nil {
		t.Fatal(err)
	}
	if connection.HostKeySHA256 != key.SHA256 {
		t.Fatal("SSH first-use identity was not observed and saved")
	}
	wrong := "SHA256:" + strings.Repeat("A", 43)
	if _, err := f.db.Exec("UPDATE ssh_connections SET host_key_sha256=$1 WHERE id=$2", wrong, connection.ID); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/hosts/%d/ssh-connections/%d/host-key", host, connection.ID)
	f.request(t, "POST", path+"/review", nil, memberCookie, f.server.URL, 403)
	f.request(t, "POST", path, []byte(`{"token":"forged"}`), memberCookie, f.server.URL, 403)
	_, raw := f.request(t, "POST", path+"/review", nil, adminCookie, f.server.URL, 200)
	var review servertrust.Review
	if json.Unmarshal(raw, &review) != nil || review.Observed != key.SHA256 || review.Previous != wrong {
		t.Fatal("SSH review does not bind old/new identities")
	}
	body, _ := json.Marshal(map[string]string{"previous_host_key_sha256": wrong, "host_key_sha256": key.SHA256, "host_key_algorithm": key.Algorithm, "token": review.Token})
	if _, err := f.db.Exec("UPDATE ssh_connections SET trust_version=gen_random_uuid() WHERE id=$1", connection.ID); err != nil {
		t.Fatal(err)
	}
	f.request(t, "POST", path, body, adminCookie, f.server.URL, 400)
	_, raw = f.request(t, "POST", path+"/review", nil, adminCookie, f.server.URL, 200)
	_ = json.Unmarshal(raw, &review)
	body, _ = json.Marshal(map[string]string{"previous_host_key_sha256": wrong, "host_key_sha256": key.SHA256, "host_key_algorithm": key.Algorithm, "token": review.Token})
	f.request(t, "POST", path, body, adminCookie, f.server.URL, 204)
	f.request(t, "POST", path, body, adminCookie, f.server.URL, 400)
}
