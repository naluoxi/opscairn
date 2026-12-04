package agentapi

import (
	"context"
	"encoding/json"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"net"
	"testing"
	"time"
)

func TestSmartAdmissionRejectsOtherStreamCategories(t *testing.T) {
	hub := NewHub()
	instance := "smart"
	agent := &agentConn{agentID: "one", smartCapable: true, smartPolicyCapable: true, smartEnabled: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	hub.RegisterConn(agent)
	client := tunnelClient(t, hub, "one")
	wrong := tunnelClient(t, hub, "other")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	opened := make(chan net.Conn, 1)
	go func() {
		conn, err := hub.OpenSmart(ctx, "one")
		if err == nil {
			opened <- conn
		}
	}()
	open := (<-agent.outCh).GetSmartOpen()
	first := &agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}
	tunnel, _ := client.Tunnel(ctx)
	_ = tunnel.Send(first)
	if _, err := tunnel.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("Smart token accepted on TCP stream", err)
	}
	files, _ := client.Files(ctx)
	_ = files.Send(first)
	if _, err := files.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("Smart token accepted on files stream", err)
	}
	execStream, _ := client.Execution(ctx)
	_ = execStream.Send(first)
	if _, err := execStream.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("Smart token accepted on execution stream", err)
	}
	docker, _ := client.Docker(ctx)
	_ = docker.Send(first)
	if _, err := docker.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("SMART token accepted on Docker stream", err)
	}
	other, _ := wrong.Smart(ctx)
	_ = other.Send(first)
	if _, err := other.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("other Agent admitted", err)
	}
	stream, _ := client.Smart(ctx)
	if err := stream.Send(first); err != nil {
		t.Fatal(err)
	}
	select {
	case conn := <-opened:
		defer conn.Close()
		peerCtx, stop := context.WithCancel(ctx)
		defer stop()
		peer := tcpstream.New(peerCtx, stop, stream)
		defer peer.Close()
		go func() { _ = json.NewEncoder(peer).Encode(execution.Response{Instance: instance}) }()
		var response execution.Response
		if err := json.NewDecoder(conn).Decode(&response); err != nil || response.Instance != instance {
			t.Fatal("legitimate Smart stream failed", err)
		}
	case <-ctx.Done():
		t.Fatal("Smart admission timed out")
	}
	replay, _ := client.Smart(ctx)
	_ = replay.Send(first)
	if _, err := replay.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("Smart token replay accepted", err)
	}
}
