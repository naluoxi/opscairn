package agentapi

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func tunnelClient(t *testing.T, h *Hub, agent string) agentv1.AgentChannelClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	server := grpc.NewServer(grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := context.WithValue(ss.Context(), agentContextKey{}, &enrollment.Agent{ID: agent})
		return handler(srv, &contextedStream{ServerStream: ss, ctx: ctx})
	}))
	agentv1.RegisterAgentChannelServer(server, NewServer(nil, nil, h))
	go server.Serve(lis)
	conn, err := grpc.NewClient("passthrough:///test", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
		return lis.Dial()
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		server.Stop()
		lis.Close()
	})
	return agentv1.NewAgentChannelClient(conn)
}

func TestTunnelAdmissionAndGeneration(t *testing.T) {
	h := NewHub()
	agent := &agentConn{agentID: "one", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(agent)
	client := tunnelClient(t, h, "one")
	wrong := tunnelClient(t, h, "two")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan net.Conn, 1)
	go func() {
		conn, err := h.DialTCP(ctx, "one", "127.0.0.1", 22)
		if err == nil {
			result <- conn
		}
	}()
	open := (<-agent.outCh).GetTunnelOpen()
	first := &agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}
	for _, client := range []agentv1.AgentChannelClient{wrong, client} {
		frame := &agentv1.TunnelFrame{SessionId: first.SessionId, Token: first.Token, Opened: first.Opened}
		if client != wrong {
			frame.Token = "wrong"
		}
		stream, _ := client.Tunnel(ctx)
		stream.Send(frame)
		_, err := stream.Recv()
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("wrong identity/token accepted: %v", err)
		}
	}
	stream, _ := client.Tunnel(ctx)
	if err := stream.Send(first); err != nil {
		t.Fatal(err)
	}
	var conn net.Conn
	select {
	case conn = <-result:
	case <-ctx.Done():
		t.Fatal("legitimate stream not admitted")
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(time.Second))
	stream.Send(&agentv1.TunnelFrame{Data: []byte("hello")})
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("forward failed: %v", err)
	}
	replay, _ := client.Tunnel(ctx)
	replay.Send(first)
	if _, err := replay.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("replay accepted: %v", err)
	}
	next := &agentConn{agentID: "one", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	oldBridge := NewTerminalBridge("old-terminal", "one")
	h.RegisterBridge(oldBridge)
	h.RegisterConn(next)
	select {
	case <-oldBridge.Closed():
	default:
		t.Fatal("old terminal survived replacement")
	}
	newBridge := NewTerminalBridge("new-terminal", "one")
	h.RegisterBridge(newBridge)
	h.unregisterGeneration("one", agent)
	select {
	case <-newBridge.Closed():
		t.Fatal("old disconnect closed a new terminal")
	default:
	}
	if actual, _ := h.Conn("one"); actual != next {
		t.Fatal("old disconnect unregistered new generation")
	}
	conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("old flow survived reconnect")
	}
}

func TestUnsupportedAndCancelledTunnel(t *testing.T) {
	h := NewHub()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	h.RegisterConn(&agentConn{agentID: "old", outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})})
	if _, err := h.DialTCP(ctx, "old", "127.0.0.1", 22); err == nil {
		t.Fatal("old Agent silently accepted")
	}
	h.RegisterConn(&agentConn{agentID: "new", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage), stop: make(chan struct{})})
	if _, err := h.DialTCP(ctx, "new", "127.0.0.1", 22); err == nil {
		t.Fatal("blocked queue did not time out")
	}
	if _, err := h.DialTCP(context.Background(), "new", "internal.example", 22); err == nil {
		t.Fatal("unresolved target accepted")
	}
}

func TestAgentTunnelLimitReleasesCancelledAdmissions(t *testing.T) {
	h := NewHub()
	agent := &agentConn{agentID: "limited", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage, 16), stop: make(chan struct{})}
	h.RegisterConn(agent)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{}, 16)
	for range 16 {
		go func() {
			defer func() { finished <- struct{}{} }()
			_, _ = h.DialTCP(ctx, "limited", "127.0.0.1", 22)
		}()
	}
	for range 16 {
		select {
		case <-agent.outCh:
		case <-time.After(time.Second):
			t.Fatal("pending admissions not queued")
		}
	}
	if _, err := h.DialTCP(ctx, "limited", "127.0.0.1", 22); err == nil {
		t.Fatal("per-Agent quota exceeded")
	}
	cancel()
	for range 16 {
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Fatal("cancelled admission leaked")
		}
	}
}

func TestTunnelHalfCloseChecksAdmittedGeneration(t *testing.T) {
	h := NewHub()
	updated := &agentConn{agentID: "fixture", tunnelCapable: true, halfCloseCapable: true, outCh: make(chan *agentv1.ControlMessage, 1)}
	legacy := &agentConn{agentID: "fixture", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage, 1)}
	h.RegisterConn(updated)
	if !h.SupportsTunnelHalfClose(updated.agentID) {
		t.Fatal("missing half-close support")
	}
	h.admitAgent = func(_ context.Context, _ string, admit func() error) error {
		h.RegisterConn(legacy)
		return admit()
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := h.DialTCPHalfClose(ctx, updated.agentID, "127.0.0.1", 80); err == nil {
		t.Fatal("generation changed during authorization")
	}
	h.admitAgent = nil
	if h.SupportsTunnelHalfClose(legacy.agentID) || !h.SupportsTunnel(legacy.agentID) {
		t.Fatal("legacy Agent should still support regular tunnels only")
	}
	if _, err := h.DialTCPHalfClose(ctx, legacy.agentID, "127.0.0.1", 80); err == nil || len(legacy.outCh)+len(updated.outCh) != 0 {
		t.Fatal("fallback to an incompatible tunnel")
	}
}
