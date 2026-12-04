//go:build linux || darwin

package shellsession

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

func TestSnapshotWhileRunningAndAfterCancellation(t *testing.T) {
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan execution.Result, 1)
	go func() {
		result, _ := s.Execute(ctx, 1, "printf ready; printf diagnostic >&2; sleep 20")
		done <- result
	}()
	var snapshot execution.Result
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snapshot, err = s.Lookup(1)
		if errors.Is(err, ErrBusy) && snapshot.Stdout == "ready" && snapshot.Stderr == "diagnostic" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !errors.Is(err, ErrBusy) || snapshot.Stdout != "ready" || snapshot.Stderr != "diagnostic" || snapshot.Sequence != 1 || snapshot.OutcomeKnown {
		t.Fatalf("partial output unavailable or falsely completed: %+v (%v)", snapshot, err)
	}
	if result, err := s.Snapshot(2); !errors.Is(err, ErrOrder) || result.Sequence != 2 {
		t.Fatalf("snapshot substituted another command: %+v (%v)", result, err)
	}
	cancel()
	select {
	case result := <-done:
		if result.OutcomeKnown || result.StatePreserved || result.Stdout != "ready" || result.Stderr != "diagnostic" {
			t.Fatalf("cancellation lost partial output or invented success: %+v", result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("explicit cancellation did not terminate the shell")
	}
	if err := s.CloseAndWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if snapshot.Stdout != "ready" || snapshot.Stderr != "diagnostic" {
		t.Fatal("previous snapshot mutated")
	}
}

func TestReadFrameFragmentedMarkersAndPartialProgress(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	partial := make(chan string, 4)
	done := make(chan string, 1)
	buffered := bufio.NewReaderSize(reader, 16)
	go func() {
		text, truncated, err := readFrame(buffered, []byte("\x00marker\x00"), 10, func(data []byte, _ bool) {
			if len(data) > 0 {
				partial <- string(data)
			}
		})
		if err != nil || !truncated || text != "ready01234" {
			done <- "invalid frame: " + text
			return
		}
		// Bytes after this marker belong to the next frame and must remain unread.
		next, _, err := readFrame(buffered, []byte{0}, 10)
		if err != nil {
			done <- err.Error()
			return
		}
		done <- next
	}()
	if _, err := io.WriteString(writer, "ready"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-partial:
		if got != "ready" {
			t.Fatalf("unexpected partial output: %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("output waited for the terminal marker")
	}
	for _, fragment := range []string{"0123456789\x00mar", "ker", "\x00next\x00"} {
		if _, err := io.WriteString(writer, fragment); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case result := <-done:
		if result != "next" {
			t.Fatal(result)
		}
	case <-time.After(time.Second):
		t.Fatal("fragmented marker was not recognized")
	}
}

func TestSnapshotOutputCapWhileRunning(t *testing.T) {
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		_, _ = s.Execute(ctx, 1, "head -c 1100000 /dev/zero; printf diagnostic >&2; sleep 20")
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		result, err := s.Snapshot(1)
		if errors.Is(err, ErrBusy) && result.Truncated && strings.Contains(result.Stderr, "diagnostic") {
			if len(result.Stdout) != MaxOutputBytes/2 || len(result.Stderr) > MaxOutputBytes/2 {
				t.Fatalf("partial output cap lost: stdout=%d stderr=%d", len(result.Stdout), len(result.Stderr))
			}
			cancel()
			<-done
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("bounded partial snapshot was not produced")
}
