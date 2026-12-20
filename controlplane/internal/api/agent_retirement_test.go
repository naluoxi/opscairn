package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type retirementFixture struct {
	db             *sql.DB
	service        *enrollment.Service
	admin          *auth.User
	member         *auth.User
	host           *enrollment.Host
	identity       *enrollment.EnrollResult
	stale          string
	metrics        *inventory.Store
	adminPassword  string
	memberPassword string
}

func newRetirementFixture(t *testing.T) retirementFixture {
	t.Helper()
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(983)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, adminPassword, err := audit.CreateUserWithRole(ctx, "retirement-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, memberPassword, err := audit.CreateUser(ctx, "retirement-member")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	service := enrollment.NewService(db, time.Hour, ca, ids)
	host, original, _, err := service.AddHost(ctx, "retirement-preserved-host")
	if err != nil {
		t.Fatal(err)
	}
	stale, _, err := service.IssueToken(ctx, int64(host.ID))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := service.Enroll(ctx, original, enrollment.EnrollReported{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	return retirementFixture{db: db, service: service, admin: admin, member: member, host: host,
		identity: identity, stale: stale, metrics: inventory.NewStore(db, ids), adminPassword: adminPassword, memberPassword: memberPassword}
}

func TestAgentRetirementHTTPAdministratorAndDenialAudit(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := context.Background()
	ids, err := idgen.New(984)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(f.db, time.Hour, 4, ids)
	_, memberToken, err := audit.Authenticate(ctx, f.member.Username, f.memberPassword)
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, err := audit.Authenticate(ctx, f.admin.Username, f.adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(f.db, audit, ids)
	router := gin.New()
	NewServer(f.metrics, time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).
		WithAgentEnrollment(f.service, nil, config.Enrollment{}).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	base := "/api/hosts/" + strconv.FormatInt(int64(f.host.ID), 10)
	retirePath, cleanupPath := base+"/agent-retirement", base+"/agent-monitoring-cleanup"
	body := `{"agent_id":"` + f.identity.Agent.ID + `"}`
	request := func(path, token, payload, origin string, expected int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewBufferString(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != expected {
			t.Fatalf("retirement HTTP status=%d, want=%d", response.StatusCode, expected)
		}
	}
	request(retirePath, "", body, server.URL, 401)
	request(retirePath, memberToken, body, server.URL, 403)
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='authz.denied' AND target=$1
AND detail->>'change_kind'='agent_retirement' AND detail->>'resource_type'='asset' AND detail->>'outcome'='denied'`,
		strconv.FormatInt(int64(f.host.ID), 10)).Scan(&count); err != nil || count != 1 {
		t.Fatal("ordinary-user retirement denial was not safely audited", count, err)
	}
	request(cleanupPath, "", body, server.URL, 401)
	request(cleanupPath, memberToken, body, server.URL, 403)
	request(cleanupPath, adminToken, body, "https://untrusted.invalid", 403)
	request(cleanupPath, adminToken, body, server.URL, 409)
	request(retirePath, adminToken, body, "https://untrusted.invalid", 403)
	request(retirePath, adminToken, body+` {}`, server.URL, 400)
	request(retirePath, adminToken, `{"agent_id":"`+uuid.NewString()+`"}`, server.URL, 409)
	request(retirePath, adminToken, body, server.URL, 200)
	request(retirePath, adminToken, body, server.URL, 200)
	request(cleanupPath, adminToken, body, server.URL, 200)
	// The same cookie is no longer an administrator after a current DB role change.
	if _, err := f.db.Exec(`UPDATE users SET role='user' WHERE id=$1`, f.admin.ID); err != nil {
		t.Fatal(err)
	}
	request(retirePath, adminToken, body, server.URL, 403)
}

func TestAgentRetirementCASPreservesHostAndFencesIngestion(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec(`INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES($1,$2,true)`, f.host.ID, f.member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO credentials(id,kind,ciphertext) VALUES(101,'ssh_password','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
VALUES(102,$1,'retained SSH','127.0.0.1',22,'root',101,'synthetic-pin','ssh-ed25519')`, f.host.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.metrics.SaveMetrics(ctx, f.identity.Agent.ID, inventory.Metric{CPUUsage: 20, MemoryUsage: 30, DiskUsage: 40}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.RetireAgent(ctx, f.member, f.host.ID, f.identity.Agent.ID); !errors.Is(err, pki.ErrLifecycleDenied) {
		t.Fatal("ordinary user retired identity", err)
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, f.host.ID, uuid.NewString()); !errors.Is(err, enrollment.ErrAgentLifecycleConflict) {
		t.Fatal("stale identity was accepted", err)
	}
	retired, err := f.service.RetireAgent(ctx, f.admin, f.host.ID, f.identity.Agent.ID)
	if err != nil || retired.AgentID != f.identity.Agent.ID || retired.RetiredAt.IsZero() {
		t.Fatal("retirement did not commit", err)
	}
	if _, err := f.service.Authenticate(ctx, f.identity.Credential); !errors.Is(err, enrollment.ErrCredentialInvalid) {
		t.Fatal("retired bearer credential was admitted", err)
	}
	if err := f.metrics.SaveMetrics(ctx, f.identity.Agent.ID, inventory.Metric{CPUUsage: 99}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("retired queued metrics were committed", err)
	}
	var seenBefore, seenAfter time.Time
	if err := f.db.QueryRow(`SELECT last_seen_at FROM agents WHERE id=$1`, f.identity.Agent.ID).Scan(&seenBefore); err != nil {
		t.Fatal(err)
	}
	f.service.Touch(ctx, f.identity.Agent.ID)
	if err := f.db.QueryRow(`SELECT last_seen_at FROM agents WHERE id=$1`, f.identity.Agent.ID).Scan(&seenAfter); err != nil || !seenAfter.Equal(seenBefore) {
		t.Fatal("retired heartbeat updated freshness", err)
	}
	var preserved bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosts h JOIN host_grants g ON g.host_id=h.id
JOIN ssh_connections c ON c.host_id=h.id JOIN agent_metric_samples m ON m.agent_id=$2
WHERE h.id=$1 AND g.user_id=$3 AND c.id=102)`, f.host.ID, f.identity.Agent.ID, f.member.ID).Scan(&preserved); err != nil || !preserved {
		t.Fatal("retirement removed host, grants, SSH or history", err)
	}
	if _, err := f.service.Enroll(ctx, f.stale, enrollment.EnrollReported{}); !errors.Is(err, enrollment.ErrTokenInvalid) {
		t.Fatal("old pending command took over retired host", err)
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, f.host.ID, f.identity.Agent.ID); err != nil {
		t.Fatal("exact retirement replay was not idempotent", err)
	}
	if _, _, err := f.service.IssueWebToken(ctx, f.admin, f.host.ID, true); !errors.Is(err, enrollment.ErrAgentReplacementRequired) {
		t.Fatal("re-enrollment silently omitted explicit identity replacement", err)
	}
	if _, _, err := f.service.IssueWebToken(ctx, f.admin, f.host.ID, true, uuid.NewString()); !errors.Is(err, enrollment.ErrAgentLifecycleConflict) {
		t.Fatal("wrong retired ID issued a replacement", err)
	}
	token, _, err := f.service.IssueWebToken(ctx, f.admin, f.host.ID, true, retired.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := f.service.Enroll(ctx, token, enrollment.EnrollReported{})
	if err != nil || identity.Agent.ID == retired.AgentID || identity.Agent.HostID != int64(f.host.ID) {
		t.Fatal("replacement did not create a new identity on the same host", err)
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, f.host.ID, retired.AgentID); !errors.Is(err, enrollment.ErrAgentLifecycleConflict) {
		t.Fatal("old page retired the new identity", err)
	}
	status, err := f.service.WebStatus(ctx, f.admin, f.host.ID)
	if err != nil || !status.Bound || status.AgentID != identity.Agent.ID || status.RetiredAgentID != retired.AgentID {
		t.Fatal("current and retired identities were confused", err)
	}
	var auditText string
	if err := f.db.QueryRow(`SELECT string_agg(detail::text,'') FROM audit_logs`).Scan(&auditText); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{f.stale, f.identity.Credential, f.identity.ClientKey, token} {
		if strings.Contains(auditText, secret) {
			t.Fatal("retirement audit contains identity secrets")
		}
	}
}

func TestAgentRetirementAuditRollbackAndAdmissionSerialization(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec(`ALTER TABLE audit_logs RENAME TO unavailable_audit_logs`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, f.host.ID, f.identity.Agent.ID); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("retirement ignored unavailable audit", err)
	}
	if _, err := f.service.AuthenticateByID(ctx, f.identity.Agent.ID); err != nil {
		t.Fatal("failed retirement revoked the identity", err)
	}
	if _, err := f.db.Exec(`ALTER TABLE unavailable_audit_logs RENAME TO audit_logs`); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	admission := make(chan error, 1)
	go func() {
		admission <- f.service.WithActiveAgent(ctx, f.identity.Agent.ID, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	done := make(chan error, 1)
	go func() {
		_, err := f.service.RetireAgent(ctx, f.admin, f.host.ID, f.identity.Agent.ID)
		done <- err
	}()
	select {
	case err := <-done:
		close(release)
		t.Fatal("retirement passed an in-progress admission", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	if err := <-admission; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	called := false
	if err := f.service.WithActiveAgent(ctx, f.identity.Agent.ID, func() error {
		called = true
		return nil
	}); !errors.Is(err, enrollment.ErrCredentialInvalid) || called {
		t.Fatal("post-retirement work crossed the admission fence", err)
	}
}

func TestAgentRetirementDisconnectsAcrossPanelsAndRejectsTLS(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pair, err := tls.X509KeyPair([]byte(f.identity.ClientCert), []byte(f.identity.ClientKey))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(f.identity.CACert))
	type panel struct {
		hub     *agentapi.Hub
		client  agentv1.AgentChannelClient
		control agentv1.AgentChannel_ConnectClient
		address string
	}
	var panels []panel
	for range 2 {
		hub := agentapi.NewHub()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return f.service.Authorities().ServerTLSConfig(ctx, []string{"127.0.0.1"})
		}}
		server := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsConfig)), agentapi.StreamAuth(f.service))
		agentv1.RegisterAgentChannelServer(server, agentapi.NewServer(f.service, f.metrics, hub))
		go server.Serve(listener)
		t.Cleanup(server.Stop)
		conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{pair},
		})))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		client := agentv1.NewAgentChannelClient(conn)
		control, err := client.Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := control.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: &agentv1.AgentHello{
			AgentId: f.identity.Agent.ID, Capabilities: []string{"tcp-forward-v1"},
		}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := control.Recv(); err != nil {
			t.Fatal(err)
		}
		panels = append(panels, panel{hub: hub, client: client, control: control, address: listener.Addr().String()})
	}
	var flows []net.Conn
	var bridges []<-chan struct{}
	for _, p := range panels {
		bridge := agentapi.NewTerminalBridge(uuid.NewString(), f.identity.Agent.ID)
		p.hub.RegisterBridge(bridge)
		bridges = append(bridges, bridge.Closed())
		ready := make(chan net.Conn, 1)
		go func() {
			flow, err := p.hub.DialTCP(ctx, f.identity.Agent.ID, "127.0.0.1", 22)
			if err == nil {
				ready <- flow
			}
		}()
		message, err := p.control.Recv()
		if err != nil {
			t.Fatal(err)
		}
		open := message.GetTunnelOpen()
		stream, err := p.client.Tunnel(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}); err != nil {
			t.Fatal(err)
		}
		select {
		case flow := <-ready:
			flows = append(flows, flow)
			t.Cleanup(func() { flow.Close() })
		case <-ctx.Done():
			t.Fatal("data flow did not open")
		}
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, f.host.ID, f.identity.Agent.ID); err != nil {
		t.Fatal(err)
	}
	// Panel B still has a registered connection until its periodic check. Fresh
	// admissions must already fail from database facts, before that check runs.
	if err := panels[1].hub.OpenTerminal(f.identity.Agent.ID, uuid.NewString(), "", 80, 24, false); err == nil {
		t.Fatal("another Panel dispatched a terminal in the revocation polling window")
	}
	if _, err := panels[1].hub.DialTCP(ctx, f.identity.Agent.ID, "127.0.0.1", 22); err == nil {
		t.Fatal("another Panel dispatched a tunnel in the revocation polling window")
	}
	panels[0].hub.DisconnectAgent(f.identity.Agent.ID)
	for i, p := range panels {
		if _, err := p.control.Recv(); err == nil {
			t.Fatal("retired Connect remained alive", i)
		}
		select {
		case <-bridges[i]:
		case <-ctx.Done():
			t.Fatal("retired terminal bridge remained open", i)
		}
		flows[i].SetReadDeadline(time.Now().Add(time.Second))
		_, err := flows[i].Read(make([]byte, 1))
		var network net.Error
		if err == nil || (errors.As(err, &network) && network.Timeout()) {
			t.Fatal("retired data flow remained usable", i)
		}
		if err := p.hub.OpenTerminal(f.identity.Agent.ID, uuid.NewString(), "", 80, 24, false); err == nil {
			t.Fatal("retired identity accepted a new terminal", i)
		}
	}
	if _, err := panels[1].client.RenewCertificate(ctx, &agentv1.RenewCertificateRequest{}); err == nil {
		t.Fatal("retired certificate renewed")
	}
	tlsConn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", panels[0].address, &tls.Config{
		MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{pair},
	})
	if err == nil {
		tlsConn.Close()
		t.Fatal("retired certificate completed a fresh TLS handshake")
	}
}
