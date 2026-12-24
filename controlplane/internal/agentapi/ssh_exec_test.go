package agentapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type sshExecLink struct {
	*SSHExec
	hub    *Hub
	remote *tcpstream.Conn
	cancel context.CancelFunc
}

func newSSHExecLink(t *testing.T) sshExecLink {
	t.Helper()
	h := NewHub()
	c := &agentConn{agentID: "one", sshExecCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(c)
	client := tunnelClient(t, h, "one")
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(stop)
	life, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	opened := make(chan *SSHExec, 1)
	go func() {
		x, _ := h.OpenSSHExec(life, "one")
		opened <- x
	}()
	var ticket *agentv1.FileOpen
	select {
	case msg := <-c.outCh:
		ticket = msg.GetExecutionOpen()
		if !ticket.GetSshExec() || ticket.GetNativeOperations() {
			t.Fatal("missing exec mode discriminator")
		}
	case <-ctx.Done():
		t.Fatal("no exec ticket")
	}
	first := func(sshExec bool) *agentv1.TunnelFrame {
		return &agentv1.TunnelFrame{SessionId: ticket.SessionId, Token: ticket.Token, Opened: true, SshExec: sshExec}
	}
	reject := func(mode bool) {
		wrong, err := client.Execution(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_ = wrong.Send(first(mode))
		if _, err := wrong.Recv(); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("mode mismatch or replay admitted: %v", err)
		}
	}
	reject(false)
	streamCtx, closeStream := context.WithCancel(ctx)
	t.Cleanup(closeStream)
	stream, err := client.Execution(streamCtx)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.Send(first(true)); err != nil {
		t.Fatal(err)
	}
	peer := tcpstream.New(streamCtx, closeStream, stream)
	t.Cleanup(func() { peer.Close() })
	select {
	case x := <-opened:
		if x == nil {
			t.Fatal("exec stream denied")
		}
		t.Cleanup(func() { x.Close() })
		reject(true)
		return sshExecLink{x, h, peer, cancel}
	case <-ctx.Done():
		t.Fatal("exec admission timed out")
	}
	return sshExecLink{}
}

func (x sshExecLink) start(t *testing.T) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- x.Start("echo fixture") }()
	kind, data, err := sshexec.Read(x.remote)
	if err != nil || kind != sshexec.Start || string(data) != "echo fixture" {
		t.Fatalf("command not delivered: %v", err)
	}
	if err := sshexec.Write(x.remote, sshexec.Started, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSSHExecAdmission(t *testing.T) {
	h := NewHub()
	c := &agentConn{agentID: "old", executionCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(c)
	if h.SupportsSSHExec(c.agentID) {
		t.Fatal("legacy execution capability enabled SSH commands")
	}
	if _, err := h.OpenSSHExec(t.Context(), c.agentID); !errors.Is(err, ErrSSHExecUnsupported) || len(c.outCh) != 0 {
		t.Fatalf("legacy Agent received exec request: %v", err)
	}
	x := newSSHExecLink(t)
	if !x.hub.SupportsSSHExec("one") {
		t.Fatal("independent capability not recognized")
	}
	if _, err := x.Write([]byte("unexpected")); err == nil || x.CloseWrite() == nil {
		t.Fatal("accepted stdin before Start")
	}
	x.remote.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
	var single [1]byte
	var timeout net.Error
	if _, err := x.remote.Read(single[:]); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("data received before Start: %v", err)
	}
	x.remote.SetReadDeadline(time.Time{})
	x.start(t)
	if err := x.Start("unexpected retry"); err == nil {
		t.Fatal("repeated command allowed")
	}
	x.hub.RegisterConn(&agentConn{agentID: "one", outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})})
	if _, err := x.CopyOutput(io.Discard, io.Discard); err == nil {
		t.Fatal("reconnect looked like a successful exit")
	}
}

func TestSSHExecTransport(t *testing.T) {
	x := newSSHExecLink(t)
	x.start(t)
	input := bytes.Repeat([]byte("input\x00\xff"), 100000)
	var out, stderr bytes.Buffer
	type result struct {
		status uint32
		err    error
	}
	finished := make(chan result, 1)
	go func() {
		code, err := x.CopyOutput(&out, &stderr)
		finished <- result{code, err}
	}()
	fed := make(chan error, 1)
	go func() {
		n, err := x.Write(input)
		if err == nil && n != len(input) {
			err = io.ErrShortWrite
		}
		if err == nil {
			err = x.CloseWrite()
		}
		fed <- err
	}()
	for {
		kind, data, err := sshexec.Read(x.remote)
		if err != nil {
			t.Fatal(err)
		}
		if kind == sshexec.InputEOF {
			break
		}
		if kind != sshexec.Stdin {
			t.Fatal("unexpected input frame")
		}
		if err := sshexec.Write(x.remote, sshexec.Stdout, data); err != nil {
			t.Fatal(err)
		}
		if err := sshexec.Write(x.remote, sshexec.Consumed, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-fed; err != nil {
		t.Fatal(err)
	}
	if _, err := x.Write([]byte("late")); err == nil || x.CloseWrite() != nil {
		t.Fatal("bad half-close state")
	}
	for _, frame := range []struct {
		kind sshexec.Kind
		data []byte
	}{{sshexec.Stderr, []byte("error\x00\xff")}, {sshexec.Stdout, []byte("after EOF")}, {sshexec.Exit, binary.BigEndian.AppendUint32(nil, 0xfe123456)}} {
		if err := sshexec.Write(x.remote, frame.kind, frame.data); err != nil {
			t.Fatal(err)
		}
	}
	r := <-finished
	if r.err != nil || r.status != 0xfe123456 || !bytes.Equal(out.Bytes(), append(input, "after EOF"...)) || stderr.String() != "error\x00\xff" {
		t.Fatalf("incorrect output or status: code=%d err=%v", r.status, r.err)
	}
}

func TestSSHExecInterrupt(t *testing.T) {
	t.Run("waiting_for_start_ack", func(t *testing.T) {
		x := newSSHExecLink(t)
		done := make(chan error, 1)
		go func() { done <- x.Start("wait") }()
		if kind, _, err := sshexec.Read(x.remote); err != nil || kind != sshexec.Start {
			t.Fatal("missing start request")
		}
		x.cancel()
		if err := <-done; err == nil || x.Start("retry") == nil {
			t.Fatal("lost acknowledgement allowed retry")
		}
	})
	for _, method := range []string{"cancel", "close"} {
		t.Run(method, func(t *testing.T) {
			x := newSSHExecLink(t)
			x.start(t)
			done := make(chan error, 2)
			go func() {
				_, err := x.Write(make([]byte, sshexec.ChunkSize*(sshexec.InputWindow+1)))
				done <- err
			}()
			go func() { _, err := x.CopyOutput(io.Discard, io.Discard); done <- err }()
			for range sshexec.InputWindow {
				if kind, _, err := sshexec.Read(x.remote); err != nil || kind != sshexec.Stdin {
					t.Fatal("bad stdin credit")
				}
			}
			if method == "cancel" {
				x.cancel()
			} else {
				x.Close()
			}
			for range 2 {
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("cancellation reported success")
					}
				case <-time.After(time.Second):
					t.Fatal("blocked SSH exec I/O survived cancellation")
				}
			}
		})
	}
}

type silentSSHExecStream struct{ ctx context.Context }

func (s silentSSHExecStream) Send(*agentv1.TunnelFrame) error { return nil }
func (s silentSSHExecStream) Recv() (*agentv1.TunnelFrame, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func TestSSHExecStartDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		x := &SSHExec{ctx: ctx, conn: tcpstream.New(ctx, cancel, silentSSHExecStream{ctx})}
		defer x.Close()
		before := time.Now()
		var timeout net.Error
		if err := x.Start("echo fixture"); !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatalf("did not time out waiting for start: %v", err)
		}
		if elapsed := time.Since(before); elapsed != 10*time.Second {
			t.Fatalf("unexpected start deadline: %s", elapsed)
		}
		if x.Start("again") == nil {
			t.Fatal("timed-out command allowed retry")
		}
	})
}

func TestSSHExecRejectsInvalidResponse(t *testing.T) {
	for _, invalid := range []sshexec.Kind{sshexec.Consumed, sshexec.InputEOF, sshexec.Started} {
		x := newSSHExecLink(t)
		x.start(t)
		if err := sshexec.Write(x.remote, invalid, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := x.CopyOutput(io.Discard, io.Discard); !errors.Is(err, sshexec.ErrProtocol) {
			t.Fatalf("unexpected frame %d accepted: %v", invalid, err)
		}
	}
}
