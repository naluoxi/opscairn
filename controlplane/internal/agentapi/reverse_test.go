package agentapi

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type reverseFixture struct {
	ctx    context.Context
	hub    *Hub
	agent  *agentConn
	client agentv1.AgentChannelClient
	ticket *agentv1.ReverseTicket
	result chan net.Listener
}

func requestListener(t *testing.T) *reverseFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	h := NewHub()
	c := &agentConn{agentID: "one", tunnelCapable: true, reverseCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(c)
	f := &reverseFixture{ctx: ctx, hub: h, agent: c, client: tunnelClient(t, h, c.agentID), result: make(chan net.Listener, 1)}
	go func() {
		ln, _ := h.ListenTCP(ctx, c.agentID, "127.0.0.1", 8080)
		f.result <- ln
	}()
	select {
	case msg := <-c.outCh:
		f.ticket = msg.GetReverseListen()
		if f.ticket.GetToken() == "" || f.ticket.GetSessionId() == "" {
			t.Fatal("missing listener ticket")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return f
}

func exchangeReverse(t *testing.T, stream agentv1.AgentChannel_ReverseListenClient, msg *agentv1.ReverseListenRequest) *agentv1.ReverseListenResponse {
	t.Helper()
	if err := stream.Send(msg); err != nil {
		t.Fatal(err)
	}
	reply, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func (f *reverseFixture) open(t *testing.T) (net.Listener, agentv1.AgentChannel_ReverseListenClient) {
	t.Helper()
	stream, err := f.client.ReverseListen(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := exchangeReverse(t, stream, tcpstream.ReverseClaim(f.ticket)).GetBind()
	if endpoint.GetAddress() != "127.0.0.1" || endpoint.GetPort() != 8080 {
		t.Fatalf("wrong bind: %v", endpoint)
	}
	select {
	case <-f.result:
		t.Fatal("ListenTCP returned before the Agent confirmed the bind")
	default:
	}
	if exchangeReverse(t, stream, tcpstream.ReverseRequest(agentv1.ReverseListenRequest_SIGNAL_READY)).GetState() != agentv1.ReverseListenResponse_SIGNAL_ACTIVE {
		t.Fatal("missing lease")
	}
	ln := <-f.result
	if ln == nil {
		t.Fatal("authorized listener failed")
	}
	return ln, stream
}

func rejectTicket(t *testing.T, ctx context.Context, client agentv1.AgentChannelClient, ticket *agentv1.ReverseTicket, listener bool) {
	t.Helper()
	var err error
	if listener {
		stream, openErr := client.ReverseListen(ctx)
		if openErr != nil {
			t.Fatal(openErr)
		}
		stream.Send(tcpstream.ReverseClaim(ticket))
		_, err = stream.Recv()
	} else {
		stream, openErr := client.Tunnel(ctx)
		if openErr != nil {
			t.Fatal(openErr)
		}
		stream.Send(&agentv1.TunnelFrame{Opened: true, SessionId: ticket.SessionId, Token: ticket.Token})
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected ticket rejection, got %v", err)
	}
}

func TestReverseListenerTicketsAndCleanup(t *testing.T) {
	f := requestListener(t)
	other := tunnelClient(t, f.hub, "other")
	f.hub.RegisterConn(&agentConn{agentID: "other", reverseCapable: true})
	rejectTicket(t, f.ctx, other, f.ticket, true)
	rejectTicket(t, f.ctx, f.client, &agentv1.ReverseTicket{SessionId: f.ticket.SessionId, Token: "wrong"}, true)
	rejectTicket(t, f.ctx, f.client, f.ticket, false)
	ln, control := f.open(t)
	rejectTicket(t, f.ctx, f.client, f.ticket, true)
	renew := tcpstream.ReverseRequest(agentv1.ReverseListenRequest_SIGNAL_RENEW)
	if exchangeReverse(t, control, renew).GetState() != agentv1.ReverseListenResponse_SIGNAL_ACTIVE {
		t.Fatal("renewal failed")
	}
	peer := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 45600}
	child := exchangeReverse(t, control, tcpstream.ReversePeer(peer)).GetChild()
	if child.GetSessionId() == "" || child.GetToken() == "" || child.SessionId == f.ticket.SessionId || child.Token == f.ticket.Token {
		t.Fatal("missing independent data ticket")
	}
	rejectTicket(t, f.ctx, other, child, false)
	rejectTicket(t, f.ctx, f.client, child, true)
	data, err := f.client.Tunnel(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := data.Send(&agentv1.TunnelFrame{Opened: true, SessionId: child.SessionId, Token: child.Token}); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.LocalAddr().String() != "127.0.0.1:8080" || conn.RemoteAddr().String() != peer.String() {
		t.Fatalf("unexpected addresses: %v %v", conn.LocalAddr(), conn.RemoteAddr())
	}
	rejectTicket(t, f.ctx, f.client, child, false)
	if err := data.Send(&agentv1.TunnelFrame{Data: []byte("ping")}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("wrong payload: %q %v", buf, err)
	}
	if _, err := conn.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	if msg, err := data.Recv(); err != nil || string(msg.GetData()) != "pong" {
		t.Fatalf("wrong response: %v", err)
	}

	closed := make(chan error, 1)
	go func() { closed <- ln.Close() }()
	if stop, err := control.Recv(); err != nil || stop.GetState() != agentv1.ReverseListenResponse_SIGNAL_STOP {
		t.Fatalf("missing STOP: %v", err)
	}
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("active connection survived cancellation")
	}
	select {
	case <-closed:
		t.Fatal("reported success without remote unbind confirmation")
	default:
	}
	if err := control.Send(tcpstream.ReverseRequest(agentv1.ReverseListenRequest_SIGNAL_CLOSED)); err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatal("accepted after close")
	}
}

func TestReverseListenerRevocationAndUpdate(t *testing.T) {
	for _, mode := range []string{"replacement", "retirement", "manual_update", "stream_loss", "invalid_peer"} {
		t.Run(mode, func(t *testing.T) {
			f := requestListener(t)
			ln, control := f.open(t)
			switch mode {
			case "replacement":
				f.hub.RegisterConn(&agentConn{agentID: "one", reverseCapable: true})
			case "retirement":
				f.hub.DisconnectAgent("one")
			case "manual_update":
				u := Updates{hub: f.hub}
				if u.reserve(f.agent, &UpdateTask{ID: "automatic"}) || !u.reserve(f.agent, &UpdateTask{ID: "manual", actor: 1}) {
					t.Fatal("unexpected update reservation")
				}
			case "stream_loss":
				control.CloseSend()
			case "invalid_peer":
				control.Send(tcpstream.ReversePeer(&net.TCPAddr{IP: net.IPv4zero, Port: 3000}))
				if _, err := control.Recv(); status.Code(err) != codes.InvalidArgument {
					t.Fatalf("unspecified peer accepted: %v", err)
				}
			}
			if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) || f.ctx.Err() != nil {
				t.Fatalf("listener survived %s", mode)
			}
		})
	}
}

func TestReverseOnlyOnCurrentGeneration(t *testing.T) {
	f := requestListener(t)
	c := &agentConn{agentID: "one", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage, 1)}
	f.hub.RegisterConn(c)
	if ln := <-f.result; ln != nil || f.ctx.Err() != nil {
		t.Fatal("stale bind survived reconnect")
	}
	rejectTicket(t, f.ctx, f.client, f.ticket, true)
	if f.hub.SupportsReverseTunnel("one") || !f.hub.SupportsTunnel("one") {
		t.Fatal("reverse capability inferred from forward capability")
	}
	if _, err := f.hub.ListenTCP(f.ctx, "one", "127.0.0.1", 80); err == nil || len(c.outCh) != 0 {
		t.Fatal("old Agent received a reverse bind or fallback request")
	}
}

func TestReversePendingChildQuota(t *testing.T) {
	f := requestListener(t)
	_, control := f.open(t)
	for i := range 16 {
		addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 45000 + i}
		reply := exchangeReverse(t, control, tcpstream.ReversePeer(addr))
		if i < 15 && reply.GetChild() == nil || i == 15 && reply.GetState() != agentv1.ReverseListenResponse_SIGNAL_BUSY {
			t.Fatalf("listener and pending flow quota incorrect at %d", i)
		}
	}
	if exchangeReverse(t, control, tcpstream.ReverseRequest(agentv1.ReverseListenRequest_SIGNAL_RENEW)).GetState() != agentv1.ReverseListenResponse_SIGNAL_ACTIVE {
		t.Fatal("quota pressure interrupted renewals")
	}
}

func TestReverseAdmissionTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub()
		c := &agentConn{agentID: "fixture", reverseCapable: true, outCh: make(chan *agentv1.ControlMessage, 8)}
		h.RegisterConn(c)
		at := time.Now()
		results := make(chan error, 4)
		for i := range 4 {
			go func() {
				_, err := h.ListenTCP(t.Context(), c.agentID, "127.0.0.1", 3000+i)
				results <- err
			}()
			<-c.outCh
		}
		if _, err := h.ListenTCP(t.Context(), c.agentID, "127.0.0.1", 4000); err == nil || len(c.outCh) != 0 {
			t.Fatal("fifth concurrent listener was admitted")
		}
		for range 4 {
			if err := <-results; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if time.Since(at) != reverseOpenTimeout || len(h.tunnels) != 0 {
			t.Fatal("unclaimed listener tickets pinned resources")
		}
	})
}

type stalledReverseServer struct {
	agentv1.AgentChannel_ReverseListenServer
	ctx context.Context
}

func (s *stalledReverseServer) Context() context.Context { return s.ctx }

func TestReverseServerExpiresUnclaimedSocketAndStalledLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub()
		c := &agentConn{agentID: "fixture", reverseCapable: true}
		h.RegisterConn(c)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		owner := &pendingTunnel{agent: c, ctx: ctx, cancel: cancel, listener: &reverseListener{ctx: ctx}}
		peer := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 45001}
		if h.reverseChild(owner, peer).GetChild() == nil {
			t.Fatal("failed to reserve the pending socket")
		}
		start := time.Now()
		result := make(chan error, 1)
		go func() {
			result <- h.serveReverse(owner, &stalledReverseServer{ctx: ctx}, make(chan *agentv1.ReverseListenRequest))
		}()
		time.Sleep(reverseOpenTimeout)
		synctest.Wait()
		if len(h.tunnels) != 0 {
			t.Fatal("unclaimed data ticket retained an Agent slot")
		}
		if err := <-result; status.Code(err) != codes.DeadlineExceeded || time.Since(start) != tcpstream.ReverseLease {
			t.Fatalf("stalled listener did not expire on time: %v", err)
		}
	})
}
