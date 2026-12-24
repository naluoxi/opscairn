package agentapi

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestExecutionAdmissionRejectsOtherStreamCategories(t *testing.T) {
	hub := NewHub()
	instance := strings.Repeat("a", 48)
	agent := &agentConn{agentID: "one", executionCapable: true, executionInstance: instance, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	hub.RegisterConn(agent)
	client := tunnelClient(t, hub, "one")
	wrong := tunnelClient(t, hub, "other")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	opened := make(chan net.Conn, 1)
	go func() {
		conn, err := hub.openDataStreamKind(ctx, "one", "", 0, false, true)
		if err == nil {
			opened <- conn
		}
	}()
	open := (<-agent.outCh).GetExecutionOpen()
	first := &agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}
	tunnel, _ := client.Tunnel(ctx)
	_ = tunnel.Send(first)
	if _, err := tunnel.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("execution token accepted on TCP stream", err)
	}
	files, _ := client.Files(ctx)
	_ = files.Send(first)
	if _, err := files.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("execution token accepted on files stream", err)
	}
	other, _ := wrong.Execution(ctx)
	_ = other.Send(first)
	if _, err := other.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("other Agent admitted", err)
	}
	ssh, _ := client.Execution(ctx)
	_ = ssh.Send(&agentv1.TunnelFrame{SessionId: first.SessionId, Token: first.Token, Opened: true, SshExec: true})
	if _, err := ssh.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("execution token accepted for SSH exec", err)
	}
	stream, _ := client.Execution(ctx)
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
			t.Fatal("legitimate execution stream failed", err)
		}
	case <-ctx.Done():
		t.Fatal("execution admission timed out")
	}
	replay, _ := client.Execution(ctx)
	_ = replay.Send(first)
	if _, err := replay.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("execution token replay accepted", err)
	}
}
