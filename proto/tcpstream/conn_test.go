package tcpstream

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

type testStream struct {
	ctx context.Context
	in  chan *agentv1.TunnelFrame
	out chan *agentv1.TunnelFrame
}

func (s *testStream) Send(f *agentv1.TunnelFrame) error {
	select {
	case s.out <- f:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}
func (s *testStream) Recv() (*agentv1.TunnelFrame, error) {
	select {
	case f := <-s.in:
		return f, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}
func testPair(t *testing.T) (*Conn, *Conn) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a, b := make(chan *agentv1.TunnelFrame), make(chan *agentv1.TunnelFrame)
	left := New(ctx, cancel, &testStream{ctx, a, b})
	right := New(ctx, cancel, &testStream{ctx, b, a})
	t.Cleanup(func() { left.Close(); right.Close() })
	return left, right
}

func TestHalfCloseAndDeadlines(t *testing.T) {
	left, right := testPair(t)
	left.SetDeadline(time.Now().Add(2 * time.Second))
	right.SetDeadline(time.Now().Add(2 * time.Second))
	go func() {
		left.Write([]byte("request"))
		left.CloseWrite()
	}()
	request, err := io.ReadAll(right)
	if err != nil || string(request) != "request" {
		t.Fatalf("half-close lost request: %q %v", request, err)
	}
	go func() {
		right.Write([]byte("response"))
		right.CloseWrite()
	}()
	response, err := io.ReadAll(left)
	if err != nil || string(response) != "response" {
		t.Fatalf("half-close lost response: %q %v", response, err)
	}
}

func TestCloseWriteWaitsForFlushOrCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, abort := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			stream := &testStream{ctx: ctx, out: make(chan *agentv1.TunnelFrame)}
			conn := New(ctx, cancel, stream)
			if _, err := conn.Write([]byte("last")); err != nil {
				t.Fatal(err)
			}
			closed := make(chan error, 1)
			go func() { closed <- conn.CloseWrite() }()
			synctest.Wait()
			select {
			case <-closed:
				t.Fatal("CloseWrite returned while Send was blocked")
			default:
			}
			if abort {
				cancel()
				if err := <-closed; err == nil {
					t.Fatal("cancellation reported a successful flush")
				}
				continue
			}
			if string((<-stream.out).Data) != "last" || !(<-stream.out).Eof {
				t.Fatal("missing final bytes or EOF")
			}
			if err := <-closed; err != nil {
				t.Fatal(err)
			}
			conn.Close()
		}
	})
}

func TestDeadlineCancelAndBoundedBackpressure(t *testing.T) {
	left, _ := testPair(t)
	left.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	_, err := left.Read(make([]byte, 1))
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected read timeout, got %v", err)
	}
	left.SetWriteDeadline(time.Now().Add(20 * time.Millisecond))
	_, err = left.Write(make([]byte, ChunkSize*8))
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected bounded write timeout, got %v", err)
	}
	left.Close()
	select {
	case <-left.Done():
	default:
		t.Fatal("Close did not signal owner")
	}
}

func TestRejectInvalidDataFrames(t *testing.T) {
	for _, frame := range []*agentv1.TunnelFrame{
		{Data: make([]byte, ChunkSize+1)},
		{Eof: true, Token: "replay"},
		{Data: []byte("x"), SshExec: true},
		{Data: []byte("x"), MountId: "admission-injection"},
		{Opened: true, Data: []byte("x")},
		{},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		stream := &testStream{ctx: ctx, in: make(chan *agentv1.TunnelFrame, 1), out: make(chan *agentv1.TunnelFrame)}
		conn := New(ctx, cancel, stream)
		stream.in <- frame
		select {
		case <-conn.Done():
		case <-time.After(time.Second):
			t.Fatal("invalid frame accepted")
		}
		conn.Close()
	}
}
