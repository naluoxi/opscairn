package agentapi

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestConnectionPersistenceBoundedAndCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newConnectionPersistence(ctx)
	started := make(chan struct{})
	stopped := make(chan struct{})
	if !p.enqueue(func(ctx context.Context) {
		close(started)
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2500*time.Millisecond {
			t.Error("missing bounded write deadline")
		}
		<-ctx.Done()
		close(stopped)
	}) {
		t.Fatal("initial job rejected")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	var ran atomic.Int32
	for i := 0; i < 2; i++ {
		if !p.enqueue(func(context.Context) { ran.Add(1) }) {
			t.Fatal("pending capacity unavailable")
		}
	}
	// A slow DB must not block admission or allocate unbounded goroutines.
	if p.enqueue(func(context.Context) {}) {
		t.Fatal("full queue accepted another job")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("running write did not receive connection cancellation")
	}
	if p.enqueue(func(context.Context) {}) || ran.Load() != 0 {
		t.Fatal("cancelled connection admitted/replayed work")
	}
}
