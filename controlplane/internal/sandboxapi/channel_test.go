package sandboxapi

import (
	"testing"
	"time"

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
