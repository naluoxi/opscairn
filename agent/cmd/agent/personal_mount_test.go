package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

type personalFlowServer struct {
	agentv1.UnimplementedAgentChannelServer
	first  chan *agentv1.TunnelFrame
	badAck bool
}

func (s *personalFlowServer) SpaceTunnel(stream agentv1.AgentChannel_SpaceTunnelServer) error {
	f, err := stream.Recv()
	if err != nil {
		return err
	}
	s.first <- f
	ack := &agentv1.TunnelFrame{Opened: true}
	if s.badAck {
		ack.Token = "unexpected"
	}
	if err = stream.Send(ack); err != nil {
		return err
	}
	for {
		f, err = stream.Recv()
		if err != nil {
			return nil
		}
		if f.Eof {
			return stream.Send(&agentv1.TunnelFrame{Eof: true})
		}
		if err = stream.Send(&agentv1.TunnelFrame{Data: f.Data}); err != nil {
			return err
		}
	}
}
func personalFlowClient(t *testing.T, server *personalFlowServer) agentv1.AgentChannelClient {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	g := grpc.NewServer()
	agentv1.RegisterAgentChannelServer(g, server)
	go g.Serve(listener)
	conn, err := grpc.NewClient("passthrough:///personal", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		g.Stop()
		listener.Close()
	})
	return agentv1.NewAgentChannelClient(conn)
}
func TestPersonalFlowAdmissionAndSharedSlots(t *testing.T) {
	server := &personalFlowServer{first: make(chan *agentv1.TunnelFrame, 1)}
	client := personalFlowClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	slots := make(chan struct{}, 1)
	s := &personalMountSession{ctx: ctx, client: client, slots: slots}
	conn, err := s.dial(ctx, "0123456789abcdef0123456789abcdef", "token")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	f := <-server.first
	if f.MountId != "0123456789abcdef0123456789abcdef" || f.Token != "token" || !f.Opened || len(f.SessionId) != 32 {
		t.Fatalf("incorrect admission frame: %v", f)
	}
	if _, err := s.dial(ctx, "0123456789abcdef0123456789abcdef", "token"); err == nil {
		t.Fatal("shared slot limit ignored")
	}
	conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(conn, b); err != nil || string(b) != "hello" {
		t.Fatalf("relay: %q %v", b, err)
	}
	conn.Close()
	if len(slots) != 0 {
		t.Fatal("flow slot leaked")
	}
}
func TestPersonalFlowRejectsMalformedAck(t *testing.T) {
	server := &personalFlowServer{first: make(chan *agentv1.TunnelFrame, 1), badAck: true}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s := &personalMountSession{ctx: ctx, client: personalFlowClient(t, server), slots: make(chan struct{}, 1)}
	if _, err := s.dial(ctx, "0123456789abcdef0123456789abcdef", "token"); err == nil {
		t.Fatal("malformed admission ack accepted")
	}
	if len(s.slots) != 0 {
		t.Fatal("failed flow slot leaked")
	}
}
