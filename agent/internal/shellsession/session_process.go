//go:build linux || darwin || windows

package shellsession

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

// Session retains only the most recent result. Older sequences are rejected,
// never re-executed. The lifetime context must belong to the Agent process,
// not a Connect transport. This primitive does not itself grant a resume lease.
type Session struct {
	id                      string
	op                      sync.Mutex
	mu                      sync.Mutex
	terminate               func()
	commandFrame            func(string, string) string
	controlFromStdout       bool
	stdin                   io.WriteCloser
	stdout, stderr, control *bufio.Reader
	readers                 []io.Closer
	once                    sync.Once
	readersOnce             sync.Once
	done                    chan struct{}
	exited                  chan struct{}
	sequence                uint64
	lastCommand             string
	last                    execution.Result
	running                 bool
	partialOut, partialErr  strings.Builder
	exitCode                int
	exitKnown               bool
}

func newSession() (*Session, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	return &Session{id: hex.EncodeToString(nonce[:]), done: make(chan struct{}), exited: make(chan struct{}), exitCode: -1}, nil
}

func (s *Session) watchProcess(lifetime context.Context, wait func() (int, bool)) {
	stop := context.AfterFunc(lifetime, s.Close)
	go func() {
		defer stop()
		code, known := wait()
		s.mu.Lock()
		s.exitCode, s.exitKnown = code, known
		s.mu.Unlock()
		close(s.exited)
		// Execute can still drain output already written into its pipes.
		s.stopShell()
	}()
}

func (s *Session) closeReaders() {
	s.readersOnce.Do(func() {
		for _, reader := range s.readers {
			_ = reader.Close()
		}
	})
}

func (s *Session) stopShell() {
	s.once.Do(func() {
		close(s.done)
		s.terminate()
		_ = s.stdin.Close()
	})
}

func (s *Session) Close() {
	s.stopShell()
	s.closeReaders()
}

func (s *Session) normalExitCode() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.exitKnown
}

func (s *Session) ID() string {
	return s.id
}

// CloseAndWait confirms that the owned shell process has exited. It cannot
// undo external effects that the command already caused.
func (s *Session) CloseAndWait(ctx context.Context) error {
	s.Close()
	select {
	case <-s.exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Lookup recovers the retained result without executing or writing to stdin.
func (s *Session) Lookup(sequence uint64) (execution.Result, error) {
	return s.Snapshot(sequence)
}

// Snapshot returns a bounded, immutable output snapshot, including while the
// command is running. ErrBusy does not imply that execution was cancelled.
func (s *Session) Snapshot(sequence uint64) (execution.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sequence == 0 || sequence != s.sequence {
		return execution.Result{Sequence: sequence, ExitCode: -1}, ErrOrder
	}
	result := s.last
	if s.running {
		result.Stdout, result.Stderr = s.partialOut.String(), s.partialErr.String()
		return result, ErrBusy
	}
	select {
	case <-s.done:
		result.StatePreserved = false
		result.Notice = ErrLost.Error()
	default:
	}
	return result, nil
}

// Execute serializes calls and returns facts even on state loss. A nonzero
// command exit does not reset the surviving shell's working directory/state.
func (s *Session) Execute(ctx context.Context, sequence uint64, command string) (execution.Result, error) {
	result := execution.Result{Sequence: sequence, ExitCode: -1}
	if !s.op.TryLock() {
		if snapshot, err := s.Snapshot(sequence); errors.Is(err, ErrBusy) {
			return snapshot, ErrBusy
		}
		return result, ErrBusy
	}
	defer s.op.Unlock()
	s.mu.Lock()
	if sequence == s.sequence && sequence != 0 && command == s.lastCommand {
		previous := s.last
		s.mu.Unlock()
		if !previous.OutcomeKnown {
			return previous, ErrLost
		}
		select {
		case <-s.done:
			previous.StatePreserved = false
			previous.Notice = ErrLost.Error()
		default:
		}
		return previous, nil
	}
	if sequence != s.sequence+1 || sequence == 0 {
		s.mu.Unlock()
		return result, ErrOrder
	}
	if len(command) == 0 || len(command) > MaxCommandBytes || strings.ContainsRune(command, 0) {
		s.mu.Unlock()
		return result, ErrInvalid
	}
	select {
	case <-s.done:
		s.mu.Unlock()
		result.Notice = ErrLost.Error()
		return result, ErrLost
	default:
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return result, err
	}
	// Consume before writing: a failed write may have delivered a partial command.
	s.sequence, s.lastCommand = sequence, command
	s.last, s.running = result, true
	s.partialOut.Reset()
	s.partialErr.Reset()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.last, s.running = result, false
		s.mu.Unlock()
	}()
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		s.Close()
		<-s.exited
		result.Notice = ErrLost.Error()
		return result, ErrLost
	}
	marker := "\x00" + hex.EncodeToString(nonce[:]) + ":" + strconv.FormatUint(sequence, 10) + "\x00"
	script := s.commandFrame(marker, command)
	type captured struct {
		text      string
		truncated bool
		err       error
	}
	outCh, errCh := make(chan captured, 1), make(chan captured, 1)
	controlCh := make(chan captured, 1)
	readControl := func(reader *bufio.Reader) {
		status, statusTruncated, err := readFrame(reader, []byte{0}, 16)
		if err != nil {
			controlCh <- captured{err: err}
			return
		}
		cwd, truncated, err := readFrame(reader, []byte{0}, 16*1024)
		controlCh <- captured{status + "\x00" + strings.TrimSuffix(cwd, "\n"), truncated || statusTruncated, err}
	}
	for _, pair := range []struct {
		reader *bufio.Reader
		ch     chan captured
		stderr bool
	}{{s.stdout, outCh, false}, {s.stderr, errCh, true}} {
		go func() {
			output, truncated, err := readFrame(pair.reader, []byte(marker), MaxOutputBytes/2, func(data []byte, truncated bool) {
				s.mu.Lock()
				if pair.stderr {
					s.partialErr.Write(data)
				} else {
					s.partialOut.Write(data)
				}
				s.last.Truncated = s.last.Truncated || truncated
				s.mu.Unlock()
			})
			pair.ch <- captured{output, truncated, err}
			if !pair.stderr && s.controlFromStdout {
				if err != nil {
					controlCh <- captured{err: err}
					return
				}
				readControl(pair.reader)
			}
		}()
	}
	if !s.controlFromStdout {
		go readControl(s.control)
	}
	writeCh := make(chan error, 1)
	go func() {
		_, err := io.WriteString(s.stdin, script)
		writeCh <- err
	}()
	type completed struct {
		out, errout, control captured
		writeErr             error
	}
	completedCh := make(chan completed, 1)
	go func() {
		completedCh <- completed{<-outCh, <-errCh, <-controlCh, <-writeCh}
	}()
	var capturedResult completed
	var failure error
	select {
	case capturedResult = <-completedCh:
	case <-ctx.Done():
		failure = ctx.Err()
	case <-s.done:
		failure = ErrLost
	}
	if failure != nil {
		if _, normal := s.normalExitCode(); normal {
			select {
			case capturedResult = <-completedCh:
			case <-time.After(time.Second):
				s.closeReaders()
				capturedResult = <-completedCh
				capturedResult.out.truncated, capturedResult.errout.truncated = true, true
			}
		} else {
			// A cancelled/signalled process is not a confirmed command outcome.
			s.Close()
			capturedResult = <-completedCh
		}
	} else {
		failure = errors.Join(capturedResult.writeErr, capturedResult.out.err, capturedResult.errout.err, capturedResult.control.err)
	}
	out, errout, control := capturedResult.out, capturedResult.errout, capturedResult.control
	result.Stdout, result.Stderr = out.text, errout.text
	result.Truncated = out.truncated || errout.truncated
	parts := strings.SplitN(control.text, "\x00", 2)
	if failure == nil && len(parts) == 2 && !control.truncated && filepath.IsAbs(parts[1]) {
		code, err := strconv.Atoi(parts[0])
		if err == nil && code >= 0 {
			result.ExitCode, result.CWD = code, parts[1]
			result.StatePreserved, result.OutcomeKnown = true, true
		} else {
			failure = ErrLost
		}
	} else if failure == nil {
		failure = ErrLost
	}
	if failure != nil {
		// A normal shell exit can precede a missing marker (exit, exec or
		// errexit). Wait supplies its actual exit status, not a replay guess.
		select {
		case <-s.exited:
		case <-time.After(100 * time.Millisecond):
		}
		s.Close()
		<-s.exited
		result.Notice = ErrLost.Error()
		if code, normal := s.normalExitCode(); normal {
			result.ExitCode, result.OutcomeKnown, result.StatePreserved = code, true, false
			return result, nil
		}
		return result, fmt.Errorf("%w: %v", ErrLost, failure)
	}
	return result, nil
}

// Drain excess output while retaining a bounded prefix. Peek reads available
// bytes without waiting for a delimiter, so partial output is observable.
func readFrame(reader *bufio.Reader, marker []byte, limit int, progress ...func([]byte, bool)) (string, bool, error) {
	var output bytes.Buffer
	pending := []byte{}
	truncated := false
	appendOutput := func(data []byte) {
		n := min(len(data), limit-output.Len())
		output.Write(data[:n])
		truncated = truncated || n < len(data)
		if len(progress) > 0 {
			progress[0](data[:n], truncated)
		}
	}
	for {
		if _, err := reader.Peek(1); err != nil {
			appendOutput(pending)
			return output.String(), truncated, err
		}
		chunk, _ := reader.Peek(reader.Buffered())
		previous := len(pending)
		pending = append(pending, chunk...)
		if index := bytes.Index(pending, marker); index >= 0 {
			_, _ = reader.Discard(index + len(marker) - previous)
			appendOutput(pending[:index])
			return output.String(), truncated, nil
		}
		_, _ = reader.Discard(len(chunk))
		keep := min(len(pending), len(marker)-1)
		for keep > 0 && !bytes.Equal(pending[len(pending)-keep:], marker[:keep]) {
			keep--
		}
		n := len(pending) - keep
		appendOutput(pending[:n])
		pending = append(pending[:0], pending[n:]...)
	}
}
