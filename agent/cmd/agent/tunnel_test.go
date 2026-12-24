package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func tunnelTestClient(t *testing.T, service agentv1.AgentChannelServer) agentv1.AgentChannelClient {
	t.Helper()
	transport := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	agentv1.RegisterAgentChannelServer(server, service)
	go server.Serve(transport)
	conn, err := grpc.NewClient("passthrough:///tunnel", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return transport.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		server.Stop()
		transport.Close()
	})
	return agentv1.NewAgentChannelClient(conn)
}

type tunnelTestServer struct {
	agentv1.UnimplementedAgentChannelServer
	accepted chan *tcpstream.Conn
}

func (s *tunnelTestServer) Tunnel(stream agentv1.AgentChannel_TunnelServer) error {
	first, err := stream.Recv()
	if err != nil || !first.GetOpened() || first.GetSessionId() == "" || first.GetToken() == "" {
		return err
	}
	ctx, cancel := context.WithCancel(stream.Context())
	conn := tcpstream.New(ctx, cancel, stream)
	defer conn.Close()
	select {
	case s.accepted <- conn:
	case <-ctx.Done():
	}
	<-conn.Done()
	return nil
}

func TestTunnelHalfClose(t *testing.T) {
	for _, mode := range []string{"request", "response", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			ln.SetDeadline(deadline)
			server := &tunnelTestServer{accepted: make(chan *tcpstream.Conn, 1)}
			client := tunnelTestClient(t, server)
			done := make(chan struct{})
			go func() {
				defer close(done)
				runTunnel(ctx, client, &agentv1.TunnelOpen{
					SessionId: "fixture", Token: "test", Address: "127.0.0.1", Port: uint32(ln.Addr().(*net.TCPAddr).Port),
				})
			}()
			target, err := ln.AcceptTCP()
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			target.SetDeadline(deadline)
			var panel *tcpstream.Conn
			select {
			case panel = <-server.accepted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			defer panel.Close()
			panel.SetDeadline(deadline)
			type socket interface {
				net.Conn
				CloseWrite() error
			}
			var sender, receiver socket = panel, target
			if mode == "response" {
				sender, receiver = target, panel
			}
			if _, err = sender.Write([]byte("request")); err != nil {
				t.Fatal(err)
			}
			if err := sender.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if b, err := io.ReadAll(receiver); err != nil || string(b) != "request" {
				t.Fatalf("request %q: %v", b, err)
			}
			if mode != "disconnect" {
				// A response larger than the gRPC flow-control window must
				// survive immediate close after the last frame in either direction.
				reply := bytes.Repeat([]byte("response"), 150000)
				sent := make(chan error, 1)
				go func() {
					_, err := receiver.Write(reply)
					if err == nil {
						err = receiver.CloseWrite()
					}
					receiver.Close()
					sent <- err
				}()
				got, err := io.ReadAll(sender)
				if sendErr := <-sent; err != nil || sendErr != nil || !bytes.Equal(got, reply) {
					t.Fatalf("response %d/%d, read %v, send %v", len(got), len(reply), err, sendErr)
				}
			}
			panel.Close()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("Agent retained a half-closed TCP socket after RPC termination")
			}
		})
	}
}
