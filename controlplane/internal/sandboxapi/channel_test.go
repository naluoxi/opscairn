package sandboxapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
)

func TestOutputBackpressure(t *testing.T) {
	service := &Service{}
	call := &pendingCall{events: make(chan *pb.Event, 1), done: make(chan struct{})}
	node := &connection{ctx: t.Context(), calls: map[uint64]*pendingCall{1: call}}
	event := &pb.Event{Id: 1, Body: &pb.Event_Output{Output: &pb.Output{Stream: "stdout", Text: []byte("test")}}}
	if !service.receive(node, event) {
		t.Fatal("first event rejected")
	}
	done := make(chan bool, 1)
	go func() {
		done <- service.receive(node, event)
	}()
	close(call.done)
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("one stopped consumer disconnected the node")
		}
	case <-time.After(time.Second):
		t.Fatal("output still blocked after cancellation")
	}
}

func TestRenewalDrainWaitsForAcceptedResults(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	node := &connection{ctx: ctx, calls: make(map[uint64]*pendingCall), out: make(chan *pb.Control, 8), seen: time.Now()}
	node.resources.Ready = true
	service := &Service{node: node}
	finished := make(chan error, 1)
	go func() {
		got, err := service.call(ctx, node, workspace.Request{}, nil, nil)
		if err == nil && got.ExitCode != 42 {
			err = errors.New("wrong exit code")
		}
		finished <- err
	}()
	var req *pb.Control
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case req = <-node.out:
	}
	if !service.receive(node, &pb.Event{Body: &pb.Event_Drain{Drain: true}}) || service.Available() {
		t.Fatal("draining connector still accepts requests")
	}
	if _, err := service.call(ctx, node, workspace.Request{}, nil, nil); !errors.Is(err, ErrOffline) {
		t.Fatal("new request accepted", err)
	}
	select {
	case <-node.out:
		t.Fatal("reconnect acknowledged before result delivery")
	default:
	}
	if !service.receive(node, &pb.Event{Id: req.Id, Body: &pb.Event_ResultJson{ResultJson: []byte(`{"exit_code":42}`)}}) {
		t.Fatal("result lost while draining")
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	select {
	case ack := <-node.out:
		if !ack.GetDrained() {
			t.Fatal("missing drain confirmation")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
