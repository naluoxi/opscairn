package agentapi

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type cancelledConnectServer struct {
	grpc.ServerStream
	ctx      context.Context
	first    bool
	sent     atomic.Int32
	recvDone chan struct{}
}

func (s *cancelledConnectServer) Context() context.Context { return s.ctx }

func (s *cancelledConnectServer) Send(*agentv1.ControlMessage) error {
	s.sent.Add(1)
	return nil
}

func (s *cancelledConnectServer) Recv() (*agentv1.AgentMessage, error) {
	if !s.first {
		s.first = true
		return &agentv1.AgentMessage{Sequence: 1, Payload: &agentv1.AgentMessage_Hello{
			Hello: &agentv1.AgentHello{AgentId: "agent"},
		}}, nil
	}
	<-s.ctx.Done()
	close(s.recvDone)
	return nil, s.ctx.Err()
}

func TestConnectCancellationReturnsWithFullInitialQueue(t *testing.T) {
	for _, mode := range []string{"retired", "replaced_generation"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), agentContextKey{}, &enrollment.Agent{ID: "agent"}))
			stream := &cancelledConnectServer{ctx: ctx, recvDone: make(chan struct{})}
			t.Cleanup(func() {
				cancel()
				select {
				case <-stream.recvDone:
				case <-time.After(time.Second):
					t.Error("fake transport receiver did not stop")
				}
			})
			hub := NewHub()
			var queued *agentConn
			var replacement *agentConn
			hub.admitAgent = func(_ context.Context, _ string, admit func() error) error {
				if err := admit(); err != nil {
					return err
				}
				queued, _ = hub.Conn("agent")
				for range cap(queued.outCh) {
					queued.outCh <- &agentv1.ControlMessage{}
				}
				if mode == "replaced_generation" {
					replacement = &agentConn{agentID: "agent", outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
					hub.RegisterConn(replacement)
				} else {
					queued.cancel()
				}
				return nil
			}
			server := NewServer(nil, nil, hub)
			done := make(chan error, 1)
			go func() {
				done <- server.Connect(stream)
			}()
			select {
			case err := <-done:
				if status.Code(err) != codes.Unauthenticated {
					t.Fatal("Connect returned an unexpected cancellation result", err)
				}
			case <-time.After(time.Second):
				t.Fatal("Connect blocked sending ServerHello into its full queue")
			}
			if queued == nil || len(queued.outCh) != cap(queued.outCh) || stream.sent.Load() != 0 {
				t.Fatal("test did not preserve the full queue after cancellation")
			}
			select {
			case <-queued.stop:
			default:
				t.Fatal("Connect returned without closing its generation")
			}
			current, exists := hub.Conn("agent")
			if replacement == nil && exists {
				t.Fatal("cancelled handler did not unregister its connection")
			}
			if replacement != nil && (!exists || current != replacement) {
				t.Fatal("old handler removed the replacement generation")
			}
		})
	}
}
