package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func gateAgent(t *testing.T, f *terminalFixture) (*gateterm.Service, *auth.User, gateterm.Target) {
	t.Helper()
	host, err := f.inv.HostIDByAgent(t.Context(), f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	var actor auth.User
	if err := f.db.QueryRow("SELECT id,username FROM users WHERE username='terminal-user'").Scan(&actor.ID, &actor.Username); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,true)", actor.ID, host); err != nil {
		t.Fatal(err)
	}
	ids, _ := idgen.New(995)
	access := authz.NewService(f.db, f.auth, ids)
	return gateterm.New(f.db, access, f.hub, nil, f.auth), &actor, gateterm.Target{HostID: host, Binding: f.agentID}
}

func TestGateTerminalAgentAdmissionAndRevocation(t *testing.T) {
	f := newTerminalFixture(t, false)
	s, actor, target := gateAgent(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	check := func(ctx context.Context) error { return ctx.Err() }
	stale := target
	stale.Binding = "replaced-agent"
	if _, err := s.Open(ctx, actor, stale, 80, 24, check); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("stale Agent identity accepted", err)
	}
	if _, err := s.Open(ctx, actor, target, 80, 24, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("missing gateway authorization accepted", err)
	}
	if _, err := f.db.Exec("ALTER TABLE audit_logs RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, actor, target, 80, 24, check); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("dispatched without a persisted intent", err)
	}
	if _, err := f.db.Exec("ALTER TABLE unavailable RENAME TO audit_logs"); err != nil {
		t.Fatal(err)
	}
	term, err := s.Open(ctx, actor, target, 80, 24, check)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	out := make([]byte, 6)
	if _, err := io.ReadFull(term, out); err != nil || string(out) != "ready\n" {
		t.Fatal("no output from registered Agent", err)
	}
	if _, err := f.db.Exec("UPDATE host_grants SET agent_terminal=false WHERE user_id=$1", actor.ID); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case <-ctx.Done():
			t.Fatal("revoked terminal left running")
		case msg := <-f.messages:
			if req := msg.GetTerminalOpen(); req != nil && req.GetSessionId() != term.SessionID() {
				t.Fatal("unauthorized terminal request dispatched")
			}
			if msg.GetTerminalClose().GetSessionId() == term.SessionID() {
				term.Close()
				var count int
				if err := f.db.QueryRow(`SELECT count(DISTINCT action) FROM audit_logs
WHERE detail->>'session_id'=$1 AND action IN ('terminal.open.requested','terminal.open.dispatched','terminal.close')`, term.SessionID()).Scan(&count); err != nil || count != 3 {
					t.Fatal("incomplete Agent session audit", count, err)
				}
				return
			}
		}
	}
}

func TestGateTerminalRealAgent(t *testing.T) {
	f := newTerminalFixture(t, true)
	s, actor, target := gateAgent(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	term, err := s.Open(ctx, actor, target, 80, 24, func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	if err := term.Resize(107, 43); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(term, "printf 'OPS_%s ' GATE; stty size; exit 7\n"); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(term)
	var exit interface{ ExitStatus() int }
	if !bytes.Contains(out, []byte("OPS_GATE 43 107")) || !errors.As(err, &exit) || exit.ExitStatus() != 7 {
		t.Fatal("expected resized PTY and exit status 7", err)
	}
}

func TestGateTerminalSavedSSH(t *testing.T) {
	f := newSSHFixture(t)
	port, _, _ := statusSSHServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ids, _ := idgen.New(995)
	audit := auth.NewService(f.db, time.Hour, 4, ids)
	access := authz.NewService(f.db, audit, ids)
	s := gateterm.New(f.db, access, nil, f.svc, audit)
	c, err := f.svc.Create(ctx, f.actor, f.hostID, sshaccess.CreateRequest{
		Name: "saved", Address: "127.0.0.1", Port: port, Username: "tester", AuthType: "ssh_password", Password: "isolated-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	target := gateterm.Target{HostID: f.hostID, ConnectionID: c.ID}
	if err := f.db.QueryRow("SELECT binding FROM ssh_access_targets WHERE ssh_connection_id=$1", c.ID).Scan(&target.Binding); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	if _, err := s.Open(ctx, f.actor, target, 80, 24, check); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("missing SSH ACL accepted", err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id) VALUES($1,$2)", f.actor.ID, f.hostID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO ssh_connection_grants(user_id,host_id,connection_id) VALUES($1,$2,$3)", f.actor.ID, f.hostID, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, f.actor, target, 80, 24, check); !errors.Is(err, sshaccess.ErrDenied) {
		t.Fatal("missing gateway service fell back to a direct dial", err)
	}
	routes := gateway.New(f.db, access, audit, nil, f.svc.GatewayClient)
	f.svc.WithGateway(routes)
	if conn, err := routes.DialBoundSSH(ctx, f.actor, c.ID, c.Address, c.Port, "stale"); err == nil {
		conn.Close()
		t.Fatal("gateway route ignored a stale trust version")
	}
	if _, _, err := f.svc.OpenBoundTerminal(ctx, f.actor, f.hostID, c.ID, "stale", 80, 24); !errors.Is(err, sshaccess.ErrNotFound) {
		t.Fatal("credential lookup accepted a stale trust version", err)
	}
	var checked atomic.Bool
	revoked := func(context.Context) error {
		if checked.Swap(true) {
			return authz.ErrDenied
		}
		return nil
	}
	if _, err := s.Open(ctx, f.actor, target, 80, 24, revoked); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("grant revoked during handshake accepted", err)
	}
	term, err := s.Open(ctx, f.actor, target, 80, 24, check)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	if err := term.Resize(130, 40); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(term, "echo"); err != nil {
		t.Fatal(err)
	}
	out := make([]byte, 4)
	if _, err := io.ReadFull(term, out); err != nil || string(out) != "echo" {
		t.Fatal("saved SSH PTY echo failed", err)
	}
	if _, err := f.db.Exec("UPDATE ssh_connections SET trust_version=gen_random_uuid() WHERE id=$1", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := term.Read(out); err == nil || ctx.Err() != nil {
		t.Fatal("active SSH session survived a trust change", err)
	}
	term.Close()
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='ssh.terminal.close' AND detail->>'session_id'=$1", term.SessionID()).Scan(&count); err != nil || count != 1 {
		t.Fatal("expected one close audit for this SSH session", count, err)
	}
}
