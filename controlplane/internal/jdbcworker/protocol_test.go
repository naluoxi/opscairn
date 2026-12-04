package jdbcworker

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReplyFrameAllocationBounds(t *testing.T) {
	for _, size := range []uint32{0, 46, maxResponseBytes + 1, ^uint32(0)} {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.BigEndian, size)
		if _, err := readFrame(&b); !errors.Is(err, ErrProtocol) {
			t.Fatalf("accepted frame length %d", size)
		}
	}
}

func TestResultRejectsInvalidUTF8AndInventedKinds(t *testing.T) {
	for _, cell := range []Cell{{Kind: Text, Data: []byte{0xf0, 0x9f}}, {Kind: 9}, {Kind: Null, Data: []byte("invented")}} {
		e := &encoder{}
		e.text("ok")
		e.value(true)
		e.value(true)
		e.value(false)
		e.value(false)
		e.value(int32(0))
		e.text("")
		e.text("")
		e.text("")
		e.text("")
		e.text("")
		e.value(int32(0))
		e.value(int64(-1))
		e.value(uint64(0))
		e.value(uint64(0))
		e.text("")
		e.value(uint32(1))
		e.text("value")
		e.text("CLOB")
		e.text("")
		e.text("")
		e.text("")
		e.value(uint32(1))
		e.value(cell.Kind)
		e.value(false)
		e.value(false)
		e.data(cell.Data)
		d := &decoder{Reader: bytes.NewReader(e.Bytes())}
		_ = decodeResult(d, wireHeader{})
		if d.err == nil {
			t.Fatal("accepted invalid returned cell")
		}
	}
}

func TestLimitsCannotExpandBackendBudget(t *testing.T) {
	for _, l := range []Limits{{1001, 1, 1024}, {1, 65537, 1024}, {1, 1, maxResultBytes + 1}, {1, 1, -1}} {
		if _, err := l.normalized(); err == nil {
			t.Fatal("accepted expanded budget")
		}
	}
	if !plainName("FREEPDB1.example") || plainName("FREEPDB1)(HOST=other") || plainName(strings.Repeat("a", 256)) {
		t.Fatal("descriptor field validation")
	}
}

func TestCancellationWritesCannotOvertakeOriginal(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(map[bool]string{true: "cancel_before_write", false: "original_before_cancel"}[skip], func(t *testing.T) {
			reader, writer := io.Pipe()
			p := &Process{input: writer, dead: make(chan struct{}), ready: make(chan error, 1), pending: make(map[uint64]*pending), slots: make(chan struct{}, 4), controls: make(chan struct{}, 2), writes: make(chan writeRequest, 6)}
			defer reader.Close()
			defer p.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			original, err := p.enqueue(ctx, opExecute, 12, 3, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if skip {
				cancel()
			}
			body := &encoder{}
			body.value(original.header.ID)
			control, err := p.enqueue(context.Background(), opCancel, 12, 3, body.Bytes(), true)
			if err != nil {
				t.Fatal(err)
			}
			go p.writeLoop()
			if !skip {
				raw, err := readFrame(reader)
				if err != nil {
					t.Fatal(err)
				}
				d := &decoder{Reader: bytes.NewReader(raw)}
				if d.header().ID != original.header.ID {
					t.Fatal("cancel overtook original")
				}
			} else {
				select {
				case result := <-original.output:
					if result.result.Code != "jdbc_not_dispatched" || !result.result.Known || result.err != context.Canceled {
						t.Fatal("unsent operation reported as dispatched")
					}
				case <-time.After(time.Second):
					t.Fatal("cancelled queued operation retained")
				}
			}
			raw, err := readFrame(reader)
			if err != nil {
				t.Fatal(err)
			}
			d := &decoder{Reader: bytes.NewReader(raw)}
			if d.header().ID != control.header.ID {
				t.Fatal("wrong control order")
			}
		})
	}
}

type observedWriter struct {
	io.WriteCloser
	once    sync.Once
	started chan struct{}
}

func (w *observedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	return w.WriteCloser.Write(p)
}

func TestCancelledCloseUnderLongWriterBackpressureRetainsCleanup(t *testing.T) {
	reader, pipe := io.Pipe()
	writer := &observedWriter{WriteCloser: pipe, started: make(chan struct{})}
	p := &Process{input: writer, dead: make(chan struct{}), ready: make(chan error, 1), pending: make(map[uint64]*pending), slots: make(chan struct{}, 4), controls: make(chan struct{}, 2), writes: make(chan writeRequest, 6)}
	defer reader.Close()
	defer p.Close()
	_, err := p.enqueue(context.Background(), opExecute, 99, 1, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	go p.writeLoop()
	<-writer.started
	session := &Session{worker: p, handle: 7, revision: 1}
	expired, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err = session.Close(expired); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("queued close did not withdraw", err)
	}
	if session.closed {
		t.Fatal("unwritten Close discarded cleanup handle")
	}
	done := make(chan error, 1)
	go func() {
		// Longer than the cancellation grace: the preceding pipe write remains
		// blocked while the cancelled Close is already known not dispatched.
		time.Sleep(3100 * time.Millisecond)
		if _, err := readFrame(reader); err != nil {
			done <- err
			return
		}
		data, err := readFrame(reader)
		if err != nil {
			done <- err
			return
		}
		d := &decoder{Reader: bytes.NewReader(data)}
		h := d.header()
		if h.Operation != opClose || h.Handle != 7 {
			done <- errors.New("withdrawn Close or cancel reached pipe")
			return
		}
		p.mu.Lock()
		request := p.pending[h.ID]
		delete(p.pending, h.ID)
		p.mu.Unlock()
		request.writeState.Store(3)
		request.release()
		request.output <- reply{result: Result{Code: "ok", Known: true, Handle: 7, Revision: 2}}
		done <- nil
	}()
	clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err = session.Close(clean); err != nil {
		t.Fatal("valid cleanup after backpressure failed", err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if !session.closed {
		t.Fatal("acknowledged Close retained live state")
	}
}
