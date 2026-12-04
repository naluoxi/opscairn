package jdbcworker

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

// These tests control frame delivery so the probe, cancellation and a new
// reservation can be interleaved without depending on thread scheduling.
func idleTestProcess(t *testing.T) *Process {
	t.Helper()
	reader, writer := io.Pipe()
	p := &Process{
		input: writer, dead: make(chan struct{}), exited: make(chan struct{}),
		pending: make(map[uint64]*pending), lastActivity: time.Now(),
		slots: make(chan struct{}, 4), controls: make(chan struct{}, 2), writes: make(chan writeRequest, 6),
	}
	t.Cleanup(func() { p.Close(); reader.Close() })
	return p
}

func takeFrame(t *testing.T, p *Process, operation byte) *pending {
	t.Helper()
	select {
	case item := <-p.writes:
		if item.request.header.Operation != operation {
			t.Fatalf("expected operation %d, got %d", operation, item.request.header.Operation)
		}
		item.request.writeState.Store(2)
		return item.request
	case <-time.After(time.Second):
		t.Fatalf("missing operation %d", operation)
		return nil
	}
}

func deliverFrame(p *Process, q *pending, code string) {
	p.mu.Lock()
	delete(p.pending, q.header.ID)
	if q.header.Operation != opIdle {
		p.lastActivity = time.Now()
	}
	p.mu.Unlock()
	q.writeState.Store(3)
	q.release()
	result := Result{Code: code, Known: true}
	q.output <- reply{result: result, err: result.failure()}
	synctest.Wait()
}

func TestIdleProbeRacesOpenAndRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, err := NewRuntime(&Store{}, Config{})
		if err != nil || r.idleTimeout != 15*time.Minute {
			t.Fatalf("unexpected default idle timeout: %v, %v", r, err)
		}
		p := idleTestProcess(t)
		r.process = p
		go p.watchIdle(r.idleTimeout)
		time.Sleep(r.idleTimeout)
		probe := takeFrame(t, p, opIdle)
		if !p.acquireUse() {
			t.Fatal("a probing generation must still accept an Open")
		}
		deliverFrame(p, probe, "ok")
		time.Sleep(2 * r.idleTimeout)
		synctest.Wait()
		if p.draining || len(p.writes) != 0 {
			t.Fatal("probe raced an open reservation")
		}
		p.releaseUse()
		time.Sleep(r.idleTimeout - time.Second)
		if len(p.writes) != 0 {
			t.Fatal("idle time accrued while opening")
		}
		time.Sleep(time.Second)
		deliverFrame(p, takeFrame(t, p, opIdle), "jdbc_busy")
		if p.draining {
			t.Fatal("an unreleased physical handle permitted shutdown")
		}
		time.Sleep(r.idleTimeout)
		deliverFrame(p, takeFrame(t, p, opIdle), "ok")
		if !p.draining || p.acquireUse() {
			t.Fatal("retiring worker accepted a new reservation")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		if _, err := r.reserve(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cancel while waiting for process exit: %v", err)
		}
		result, err := p.call(context.Background(), opExecute, 7, 1, nil)
		if !errors.Is(err, ErrLost) || result.Code != "jdbc_not_dispatched" || !result.Known {
			t.Fatal("stale session dispatched SQL during retirement")
		}
		waiter := make(chan error, 1)
		go func() { _, err := r.reserve(context.Background()); waiter <- err }()
		synctest.Wait()
		r.Close()
		close(p.exited)
		if err := <-waiter; !errors.Is(err, ErrLost) {
			t.Fatalf("shutdown allowed a replacement generation: %v", err)
		}
	})
}

func TestUnknownRequestPreventsIdleUntilTerminalAndCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := idleTestProcess(t)
		const idle = 15 * time.Minute
		go p.watchIdle(idle)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan Result, 1)
		go func() { r, _ := p.call(ctx, opExecute, 1, 1, nil); done <- r }()
		original := takeFrame(t, p, opExecute)
		cancel()
		deliverFrame(p, takeFrame(t, p, opCancel), "jdbc_cancel_requested")
		time.Sleep(3 * time.Second)
		deliverFrame(p, takeFrame(t, p, opAbort), "jdbc_cancel_unconfirmed")
		if result := <-done; result.Known || !original.abandoned {
			t.Fatal("dispatched cancellation lost its unknown outcome")
		}
		time.Sleep(2 * idle)
		synctest.Wait()
		if len(p.writes) != 0 {
			t.Fatal("unexpected probe or replay before terminal reply")
		}
		// An abandoned handle can require a later control frame. Keep the
		// entire cleanup alive, including time before it obtains a writer slot.
		finish := make(chan struct{})
		p.backgroundCleanup(func() { <-finish })
		deliverFrame(p, original, "ok")
		time.Sleep(2 * idle)
		synctest.Wait()
		if len(p.writes) != 0 {
			t.Fatal("probe before cleanup finished")
		}
		close(finish)
		synctest.Wait()
		time.Sleep(idle)
		deliverFrame(p, takeFrame(t, p, opIdle), "ok")
		if !p.draining {
			t.Fatal("final cleanup did not re-enable idle retirement")
		}
		close(p.exited)
	})
}

func TestStaleIdleReplyCannotRetireNewlyOpenedConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := idleTestProcess(t)
		const idle = 50 * time.Millisecond
		go p.watchIdle(idle)
		time.Sleep(idle)
		probe := takeFrame(t, p, opIdle)
		// Java observed an empty worker. A whole Open finished before its
		// reply was consumed, leaving a live handle with no outstanding frame.
		if !p.acquireUse() {
			t.Fatal("open reservation declined")
		}
		p.releaseUse()
		time.Sleep(2 * idle)
		deliverFrame(p, probe, "ok")
		if p.draining {
			t.Fatal("stale empty reply discarded the new connection")
		}
		time.Sleep(idle)
		next := takeFrame(t, p, opIdle)
		// An unanswered probe provides no evidence that the handle is gone.
		time.Sleep(3 * time.Second)
		deliverFrame(p, next, "ok")
		if p.draining {
			t.Fatal("timed-out probe permitted shutdown")
		}
		p.Close()
	})
}
