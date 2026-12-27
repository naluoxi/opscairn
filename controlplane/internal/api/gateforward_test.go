package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"golang.org/x/crypto/ssh"
)

type gateForwardFixture struct {
	db           *sql.DB
	ids          *idgen.Generator
	actor, admin *auth.User
	access       *authz.Service
	saved        *sshaccess.Service
	routes       *gateway.Service
	service      *gateterm.Service
}

func newGateForwardFixture(t *testing.T, db *sql.DB, hub *agentapi.Hub) *gateForwardFixture {
	t.Helper()
	ids, _ := idgen.New(989)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, err := audit.CreateUserWithRole(t.Context(), "forward-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	actor, _, err := audit.CreateUser(t.Context(), "forward-user")
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	saved := sshaccess.NewService(db, ids, vault, access, audit)
	routes := gateway.New(db, access, audit, hub, saved.GatewayClient)
	saved.WithGateway(routes)
	return &gateForwardFixture{
		db: db, ids: ids, actor: actor, admin: admin, access: access, saved: saved,
		routes: routes, service: gateterm.New(db, access, hub, saved, audit),
	}
}

func (f *gateForwardFixture) savedTarget(t *testing.T, path gateway.Path) gateterm.Target {
	t.Helper()
	host := f.ids.NewID()
	if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES($1,'forwarding-'||$1::bigint::text)", host); err != nil {
		t.Fatal(err)
	}
	port, _ := forwardingSSHServer(t)
	c, err := f.saved.Create(t.Context(), f.admin, host, sshaccess.CreateRequest{
		Name: "ssh", Address: "127.0.0.1", Port: port, Username: "tester", AuthType: "ssh_password", Password: "isolated-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !path.Direct() {
		tx, err := f.access.AdminTransaction(t.Context(), f.admin)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := f.routes.Save(t.Context(), tx, "ssh", c.ID, path, c.Address, c.Port); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	target := gateterm.Target{HostID: host, ConnectionID: c.ID}
	if err := f.db.QueryRow("SELECT binding FROM ssh_access_targets WHERE ssh_connection_id=$1", c.ID).Scan(&target.Binding); err != nil {
		t.Fatal(err)
	}
	if conn, err := f.routes.Dial(t.Context(), f.actor, "ssh", c.ID, c.Address, c.Port); !errors.Is(err, authz.ErrDenied) {
		if conn != nil {
			conn.Close()
		}
		t.Fatal("forwarding actor was allowed to use the ordinary SSH path", err)
	}
	return target
}

// The target waits for EOF before replying, so dropping the write half or
// closing both directions prematurely fails the same round trip.
func replyAfterEOF(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(12 * time.Second))
				msg, err := io.ReadAll(io.LimitReader(c, 256))
				if err == nil && string(msg) == "ping" {
					_, _ = io.WriteString(c, "pong")
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func (f *gateForwardFixture) grant(t *testing.T, target gateterm.Target, allowed bool) {
	t.Helper()
	grant := authz.Grant{HostID: target.HostID, SSHConnectionIDs: []idgen.ID{}}
	if allowed {
		if target.ConnectionID == 0 {
			grant.AgentTerminal = true
		} else {
			grant.SSHConnectionIDs = []idgen.ID{target.ConnectionID}
		}
	}
	if err := f.access.SetHostGrant(t.Context(), f.admin, f.actor.ID, grant, true); err != nil {
		t.Fatal(err)
	}
}

func (f *gateForwardFixture) exercise(t *testing.T, target gateterm.Target) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	port := replyAfterEOF(t)
	var revoked atomic.Bool
	check := func(ctx context.Context, address string, p int) error {
		if revoked.Load() || p != port || address != "127.0.0.1" {
			return authz.ErrDenied
		}
		return ctx.Err()
	}
	if _, err := f.service.Forward(f.actor, target, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("missing policy accepted", err)
	}
	dialer, err := f.service.Forward(f.actor, target, check)
	if err != nil {
		t.Fatal(err)
	}
	f.grant(t, target, false)
	if _, err := dialer.DialContext(ctx, "127.0.0.1", port); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("host visibility alone permitted forwarding", err)
	}
	f.grant(t, target, true)
	if _, err := dialer.DialContext(ctx, "127.0.0.1", port-1); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("wrong port was not denied", err)
	}
	conn, err := dialer.DialContext(ctx, "::ffff:127.0.0.1", port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(conn)
	if err != nil || string(out) != "pong" {
		t.Fatal("no response after request EOF", err)
	}
	conn.Close()
	held, err := dialer.DialContext(ctx, "localhost", port)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	revoked.Store(true)
	start := time.Now()
	if _, err := held.Read(make([]byte, 1)); err == nil || ctx.Err() != nil || time.Since(start) > 8*time.Second {
		t.Fatal("active forward survived revocation", err)
	}
	if _, err := dialer.DialContext(ctx, "localhost", port); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("new forward survived revocation", err)
	}
	revoked.Store(false)
	active, err := dialer.DialContext(ctx, "localhost", port)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	f.grant(t, target, false)
	start = time.Now()
	if _, err := active.Read(make([]byte, 1)); err == nil || ctx.Err() != nil || time.Since(start) > 8*time.Second {
		t.Fatal("active forward survived revocation of terminal access", err)
	}
	if _, err := dialer.DialContext(ctx, "localhost", port); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("new forward survived revocation of terminal access", err)
	}
}

func TestGateForwardSSH(t *testing.T) {
	f := newGateForwardFixture(t, terminalTestDB(t), nil)
	jump := f.savedTarget(t, gateway.Path{})
	f.exercise(t, jump)
	target := f.savedTarget(t, gateway.Path{SSH: jump.ConnectionID})
	f.exercise(t, target)
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='gateway.open' AND detail->>'connection_id'=$1::bigint::text", jump.ConnectionID).Scan(&count); err != nil || count != 3 {
		t.Fatal("jump server not used for all three authorized calls", count, err)
	}
	f.grant(t, target, true)
	check := func(ctx context.Context, _ string, _ int) error { return ctx.Err() }
	dialer, err := f.service.Forward(f.actor, target, check)
	if err != nil {
		t.Fatal(err)
	}
	port := replyAfterEOF(t)
	if _, err := f.db.Exec("UPDATE ssh_connections SET host_key_sha256='SHA256:not-the-pinned-key' WHERE id=$1", jump.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if conn, err := dialer.DialContext(t.Context(), "127.0.0.1", port); err == nil {
		conn.Close()
		t.Fatal("untrusted gateway was accepted or silently bypassed")
	}
	if _, err := f.db.Exec("UPDATE ssh_connections SET trust_version=gen_random_uuid() WHERE id=$1", target.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if _, err := dialer.DialContext(t.Context(), "127.0.0.1", port); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("stale SSH binding reached the broken gateway", err)
	}
}

func TestGatewaySavedChannelAudit(t *testing.T) {
	f := gatewayFixture(t)
	hub := agentapi.NewHub()
	upstream := newGateForwardFixture(t, f.db, hub)
	target := upstream.savedTarget(t, gateway.Path{})
	f.gate.Start(t.Context(), gateVault(t, f.accounts), hub, upstream.service)
	t.Cleanup(f.gate.Close)
	f.setSSHAccess(t, f.admin, true)
	settings := f.save(t, gateConfig(t, f.gate, f.admin))
	key, _ := f.addKey(t)
	client, err := gateDial(t, settings, f.admin.Username+"+1+1", ssh.PublicKeys(key))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	// One login, two independent forwards to the same endpoint, then three
	// requests rejected by the forwarding-only upstream SSH server.
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(replyAfterEOF(t)))
	for range 2 {
		conn, err := client.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := io.WriteString(conn, "ping"); err != nil {
			t.Fatal(err)
		}
		if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if out, err := io.ReadAll(conn); err != nil || string(out) != "pong" {
			t.Fatal("forward failed", err)
		}
	}
	for kind, start := range map[string]func(*ssh.Session) error{
		"exec": func(s *ssh.Session) error { return s.Start("true") },
		"sftp": func(s *ssh.Session) error { return s.RequestSubsystem("sftp") },
	} {
		session, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		if start(session) == nil {
			t.Fatal("forward-only upstream accepted", kind)
		}
	}
	scope := auth.SSHListenerScope(f.adminLogin, target.ConnectionID, target.Binding, "no")
	ticket, err := f.accounts.VerifyStepUp(t.Context(), f.admin.ID, f.adminLogin, scope, auth.Reauthentication{Password: f.password})
	if err != nil {
		t.Fatal(err)
	}
	policy := sshgate.PolicyChange{ConnectionID: target.ConnectionID, Version: target.Binding, GatewayPorts: "no"}
	if err := f.gate.SaveListenerPolicy(t.Context(), f.admin, f.adminLogin, policy, ticket); err != nil {
		t.Fatal(err)
	}
	if ln, err := client.Listen("tcp", "127.0.0.1:5432"); err == nil {
		ln.Close()
		t.Fatal("upstream accepted tcpip-forward")
	}
	// A channel can signal EOF to the peer before its close audit commits.
	waitTerminal(t, func() bool {
		var closed int
		if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action LIKE 'ssh_gateway.%.close'").Scan(&closed); err != nil {
			t.Fatal(err)
		}
		return closed == 5
	})
	for substep, expected := range map[string]map[string]int{
		"ssh.forward.requested": {"ssh_gateway.forward": 2, "ssh_gateway.listen": 1},
		"ssh.session.requested": {"ssh_gateway.exec": 1, "ssh_gateway.sftp": 1},
	} {
		page, err := f.accounts.AuditOperations(t.Context(), f.admin, auth.AuditFilter{Action: substep}, 1, "")
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]int)
		for _, row := range page.Items {
			got[row.Action]++
			status := "failed"
			if row.Action == "ssh_gateway.forward" {
				status = "succeeded"
			}
			if row.EventCount != 3 || row.Status != status {
				t.Fatalf("wrong grouping for %s: %+v", substep, row)
			}
		}
		if !maps.Equal(got, expected) {
			t.Fatalf("%s channels: got %v, expected %v", substep, got, expected)
		}
	}
}

func TestGateForwardRejectsOldAgent(t *testing.T) {
	agent := newTerminalFixture(t, false)
	service, actor, target := gateAgent(t, agent)
	dialer, err := service.Forward(actor, target, func(ctx context.Context, _ string, _ int) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dialer.DialContext(t.Context(), "127.0.0.1", 5432); !errors.Is(err, gateterm.ErrAgentHalfClose) {
		t.Fatal("expected an explicit Agent upgrade error", err)
	}
}

func TestGateForwardRealAgent(t *testing.T) {
	if os.Getenv("OPSCAIRN_TEST_AGENT_HOST") != "" {
		t.Skip("loopback service requires a local Agent")
	}
	agent := newTerminalFixture(t, true)
	f := newGateForwardFixture(t, agent.db, agent.hub)
	host, err := agent.inv.HostIDByAgent(t.Context(), agent.agentID)
	if err != nil {
		t.Fatal(err)
	}
	f.exercise(t, gateterm.Target{HostID: host, Binding: agent.agentID})
	f.exercise(t, f.savedTarget(t, gateway.Path{Agent: host}))
}
