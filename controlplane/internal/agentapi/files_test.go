package agentapi

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestFileStreamAdmissionAndIsolation(t *testing.T) {
	h := NewHub()
	agent := &agentConn{agentID: "one", filesCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(agent)
	client := tunnelClient(t, h, "one")
	wrong := tunnelClient(t, h, "other")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan net.Conn, 1)
	go func() {
		conn, err := h.OpenFiles(ctx, "one")
		if err == nil {
			result <- conn
		}
	}()
	open := (<-agent.outCh).GetFileOpen()
	if open == nil {
		t.Fatal("file request was encoded as TCP forwarding")
	}
	first := &agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}
	cross, _ := client.Tunnel(ctx)
	cross.Send(first)
	if _, err := cross.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("file token admitted as TCP tunnel", err)
	}
	bad, _ := wrong.Files(ctx)
	bad.Send(first)
	if _, err := bad.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("wrong identity admitted", err)
	}
	stream, _ := client.Files(ctx)
	stream.Send(first)
	var conn net.Conn
	select {
	case conn = <-result:
	case <-ctx.Done():
		t.Fatal("file stream not admitted")
	}
	defer conn.Close()
	stream.Send(&agentv1.TunnelFrame{Data: []byte("sftp")})
	buffer := make([]byte, 4)
	conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := io.ReadFull(conn, buffer); err != nil || string(buffer) != "sftp" {
		t.Fatal("stream transfer failed", err)
	}
	replay, _ := client.Files(ctx)
	replay.Send(first)
	if _, err := replay.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("token replay admitted", err)
	}
	h.UnregisterConn("one")
	if _, err := conn.Read(buffer); err == nil {
		t.Fatal("stream survived Agent disconnect")
	}
	if _, err := h.OpenFiles(ctx, "one"); err == nil {
		t.Fatal("offline Agent accepted")
	}
	h.RegisterConn(&agentConn{agentID: "old", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})})
	if _, err := h.OpenFiles(ctx, "old"); err == nil {
		t.Fatal("TCP capability implied file capability")
	}
}

func TestNativeFileCapabilityDoesNotDowngradeToSFTP(t *testing.T) {
	h := NewHub()
	old := &agentConn{agentID: "old", filesCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(old)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if h.SupportsSFTP("old") {
		t.Fatal("files-v1 alone cannot guarantee clean SSH subsystem shutdown")
	}
	if _, err := h.OpenSFTP(ctx, "old"); err != ErrSFTPUnsupported {
		t.Fatal("SFTP sent to legacy Agent", err)
	}
	if _, err := h.OpenNativeFiles(ctx, "old"); err == nil {
		t.Fatal("native operation sent to legacy SFTP Agent")
	}
	select {
	case <-old.outCh:
		t.Fatal("unsupported operation dispatched")
	default:
	}
}

func TestUploadRequiresItsOwnCapability(t *testing.T) {
	h := NewHub()
	legacy := &agentConn{agentID: "native-without-upload", filesCapable: true, nativeFilesCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(legacy)
	if _, err := h.OpenNativeUpload(context.Background(), legacy.agentID); err == nil {
		t.Fatal("upload admitted without upload capability")
	}
	select {
	case <-legacy.outCh:
		t.Fatal("upload dispatched to old native protocol")
	default:
	}
}

func TestNewFileUploadDoesNotRequireManagementCapability(t *testing.T) {
	h := NewHub()
	upload := &agentConn{agentID: "upload-only", filesCapable: true, nativeUploadCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(upload)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := h.OpenNativeFiles(ctx, upload.agentID); err == nil {
		t.Fatal("upload-only Agent admitted management operation")
	}
	client := tunnelClient(t, h, upload.agentID)
	result := make(chan error, 1)
	go func() {
		conn, err := h.OpenNativeUpload(ctx, upload.agentID)
		if err == nil {
			conn.Close()
		}
		result <- err
	}()
	select {
	case msg := <-upload.outCh:
		open := msg.GetFileOpen()
		if open == nil || !open.GetNativeOperations() {
			t.Fatalf("upload used wrong file protocol: %v", msg)
		}
		stream, err := client.Files(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("upload-only Agent did not receive native upload")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestTextOnlyCapabilityCannotOpenManagementOrUpload(t *testing.T) {
	h := NewHub()
	agent := &agentConn{agentID: "text-only", filesCapable: true, nativeTextCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(agent)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := h.OpenNativeFiles(ctx, agent.agentID); err == nil {
		t.Fatal("text-only Agent admitted complete management")
	}
	if _, err := h.OpenNativeUpload(ctx, agent.agentID); err == nil {
		t.Fatal("text-only Agent admitted upload")
	}
	client := tunnelClient(t, h, agent.agentID)
	result := make(chan error, 1)
	go func() {
		conn, err := h.OpenNativeText(ctx, agent.agentID)
		if err == nil {
			conn.Close()
		}
		result <- err
	}()
	select {
	case msg := <-agent.outCh:
		open := msg.GetFileOpen()
		if open == nil || !open.GetNativeOperations() {
			t.Fatal("text capability used the wrong protocol")
		}
		stream, err := client.Files(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("text-only Agent did not receive native request")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
