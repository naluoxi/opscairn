package api

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
)

func TestGateReverseRequiresConfirmedSSHPolicy(t *testing.T) {
	f := newGateForwardFixture(t, terminalTestDB(t), nil)
	target := f.savedTarget(t, gateway.Path{})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	check := func(ctx context.Context, _ string, _ int) error { return ctx.Err() }
	f.grant(t, target, true)
	for _, tc := range []struct{ mode, address string }{
		{"", "127.0.0.1"}, {"unknown", "::1"}, {"yes", "127.0.0.1"},
		{"yes", "0.0.0.0"}, {"no", "127.0.0.2"}, {"no", "0.0.0.0"}, {"no", "::"},
	} {
		if _, err := f.service.Listen(ctx, f.actor, target, tc.mode, tc.address, 5432, check); !errors.Is(err, gateterm.ErrGatewayPorts) {
			t.Fatalf("unsafe GatewayPorts %q address %q: %v", tc.mode, tc.address, err)
		}
	}
	for _, addr := range []string{"localhost", "*", "db.internal", "::ffff:127.0.0.1", "fe80::1%eth0"} {
		if _, err := f.service.Listen(ctx, f.actor, target, "clientspecified", addr, 5432, check); !errors.Is(err, authz.ErrDenied) {
			t.Fatal("non-numeric or ambiguous address accepted", addr, err)
		}
	}
	if _, err := f.service.Listen(ctx, f.actor, target, "no", "127.0.0.1", 0, check); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("unapproved dynamic port accepted", err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='ssh.forward.requested'").Scan(&count); err != nil || count != 0 {
		t.Fatal("unconfirmed policy reached credential admission", count, err)
	}
	// This SSH server permits direct-tcpip but denies tcpip-forward.
	if l, err := f.service.Listen(ctx, f.actor, target, "no", "127.0.0.1", 5432, check); err == nil || errors.Is(err, gateterm.ErrGatewayPorts) {
		if l != nil {
			l.Close()
		}
		t.Fatal("the upstream forwarding policy was not enforced", err)
	}
}

func TestGateReverseRequiresCapableAgent(t *testing.T) {
	agent := newTerminalFixture(t, false)
	service, actor, target := gateAgent(t, agent)
	if _, err := service.Listen(t.Context(), actor, target, "", "127.0.0.1", 5432, func(ctx context.Context, _ string, _ int) error {
		return ctx.Err()
	}); !errors.Is(err, gateterm.ErrAgentReverse) {
		t.Fatal("legacy Agent accepted", err)
	}
}

func TestGateReverseRealAgent(t *testing.T) {
	if os.Getenv("OPSCAIRN_TEST_AGENT_HOST") != "" {
		t.Skip("loopback service requires a local Agent")
	}
	agent := newTerminalFixture(t, true)
	f := newGateForwardFixture(t, agent.db, agent.hub)
	host, err := agent.inv.HostIDByAgent(t.Context(), agent.agentID)
	if err != nil {
		t.Fatal(err)
	}
	f.exerciseReverse(t, gateterm.Target{HostID: host, Binding: agent.agentID}, "", "127.0.0.1")
}

func (f *gateForwardFixture) exerciseReverse(t *testing.T, target gateterm.Target, mode, address string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	probe, err := net.Listen("tcp", net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	endpoint := net.JoinHostPort(address, strconv.Itoa(port))
	var revoked atomic.Bool
	check := func(ctx context.Context, ip string, p int) error {
		if ip != address || port != p || revoked.Load() {
			return authz.ErrDenied
		}
		return ctx.Err()
	}
	listen := func() (net.Listener, error) {
		return f.service.Listen(ctx, f.actor, target, mode, address, port, check)
	}
	f.grant(t, target, false)
	if _, err := listen(); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("reverse bind without terminal access", err)
	}
	f.grant(t, target, true)
	l, err := listen()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.Addr().String() != endpoint {
		t.Fatal("wrong listener endpoint", l.Addr())
	}
	dial := func() net.Conn {
		c, err := net.DialTimeout("tcp", endpoint, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		return c
	}
	peer := dial()
	child, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if child.RemoteAddr().String() != peer.LocalAddr().String() {
		t.Fatal("wrong origin", child.RemoteAddr())
	}
	if _, err := io.WriteString(peer, "ping"); err != nil {
		t.Fatal(err)
	}
	if err := peer.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if out, err := io.ReadAll(child); err != nil || string(out) != "ping" {
		t.Fatal("reverse request missing", err)
	}
	if _, err := io.WriteString(child, "pong"); err != nil {
		t.Fatal(err)
	}
	if err := child.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if out, err := io.ReadAll(peer); err != nil || string(out) != "pong" {
		t.Fatal("reverse response missing after EOF", err)
	}
	child.Close()
	peer.Close()
	if err := l.Close(); err != nil {
		t.Fatal("explicit cancellation not acknowledged", err)
	}

	l, err = listen()
	if err != nil {
		t.Fatal("failed to reuse port after cancellation", err)
	}
	defer l.Close()
	active := dial()
	stream, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	dial()
	revoked.Store(true)
	if c, err := l.Accept(); err == nil {
		c.Close()
		t.Fatal("accept did not recheck the grant")
	}
	if _, err := active.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("previously accepted flow survived revocation", err)
	}
	waitFree := func() {
		waitTerminal(t, func() bool {
			reopened, err := net.Listen("tcp", endpoint)
			if err != nil {
				return false
			}
			reopened.Close()
			return true
		})
	}
	waitFree()
	revoked.Store(false)
	l, err = listen()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	stopped := make(chan error, 1)
	go func() {
		_, err := l.Accept()
		stopped <- err
	}()
	f.grant(t, target, false)
	select {
	case err := <-stopped:
		if err == nil {
			t.Fatal("accepted a connection after terminal permission was removed")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("idle listener survived revocation of terminal access")
	}
	waitFree()
}
