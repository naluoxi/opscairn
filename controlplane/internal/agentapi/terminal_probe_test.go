package agentapi

import (
	"context"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func TestTerminalProbeRequiresRemoteReplyAndCurrentOwner(t *testing.T) {
	hub := NewHub()
	conn := &agentConn{agentID: "agent", outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	hub.RegisterConn(conn)
	bridge := NewTerminalBridge("session", "agent")
	hub.RegisterBridge(bridge)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- hub.ProbeTerminal(ctx, "agent", "session", 42) }()
	request := <-conn.outCh
	if request.GetTerminalProbe().GetNonce() != 42 {
		t.Fatal("probe not sent to remote")
	}
	other := &agentConn{agentID: "other"}
	hub.deliverProbe(other, &agentv1.TerminalProbe{SessionId: "session", Nonce: 42})
	select {
	case <-done:
		t.Fatal("unrelated agent completed probe")
	default:
	}
	hub.deliverProbe(conn, &agentv1.TerminalProbe{SessionId: "session", Nonce: 42})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := hub.ProbeTerminal(ctx, "other", "session", 1); err == nil {
		t.Fatal("wrong target accepted")
	}
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if err := hub.ProbeTerminal(short, "agent", "session", 43); err == nil {
		t.Fatal("missing remote reply reported success")
	}
	replacement := &agentConn{agentID: "agent", outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	hub.RegisterConn(replacement)
	fresh := NewTerminalBridge("session", "agent")
	hub.RegisterBridge(fresh)
	hub.deliverProbe(conn, &agentv1.TerminalProbe{SessionId: "session", Nonce: 44})
	select {
	case <-fresh.probes:
		t.Fatal("stale generation delivered reply")
	default:
	}
	hub.UnregisterConn("agent")
	if err := hub.ProbeTerminal(ctx, "agent", "session", 45); err == nil {
		t.Fatal("disconnected agent accepted")
	}
}
