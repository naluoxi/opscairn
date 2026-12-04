//go:build linux || darwin

package shellsession

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestShellStateAndNoReplay(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "a 'directory")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	command := "cd " + quote(child) + "; export OC_ENV=kept; OC_LOCAL=local; kept_function() { printf function; }; false"
	r, err := s.Execute(context.Background(), 1, command)
	if err != nil || r.ExitCode != 1 || r.CWD != child || !r.StatePreserved {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = s.Execute(context.Background(), 2, "printf '%s:%s:' \"$OC_ENV\" \"$OC_LOCAL\"; kept_function; printf x >> calls")
	if err != nil || r.Stdout != "kept:local:function" || r.CWD != child {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.Execute(context.Background(), 2, "printf '%s:%s:' \"$OC_ENV\" \"$OC_LOCAL\"; kept_function; printf x >> calls"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(child, "calls"))
	if err != nil || string(data) != "x" {
		t.Fatal("duplicate executed", string(data), err)
	}
	if _, err := s.Execute(context.Background(), 2, "different"); !errors.Is(err, ErrOrder) {
		t.Fatal(err)
	}
	if _, err := s.Execute(context.Background(), 1, command); !errors.Is(err, ErrOrder) {
		t.Fatal(err)
	}
}

func TestOutputBoundsAndShellLoss(t *testing.T) {
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	r, err := s.Execute(context.Background(), 1, "head -c 1100000 /dev/zero; printf diagnostic >&2")
	if err != nil || !r.Truncated || len(r.Stdout) != MaxOutputBytes/2 || r.Stderr != "diagnostic" {
		t.Fatalf("bytes=%d truncated=%v stderr=%q err=%v", len(r.Stdout), r.Truncated, r.Stderr, err)
	}
	r, err = s.Execute(context.Background(), 2, "exit 0")
	if err != nil || !r.OutcomeKnown || r.ExitCode != 0 || r.StatePreserved {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.Execute(context.Background(), 3, "touch should-not-exist"); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
}

func TestCancelInvalidatesStateAndIsolatesSessions(t *testing.T) {
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.Execute(ctx, 1, "sleep 20"); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	if _, err := s.Execute(context.Background(), 2, "pwd"); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	other, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	r, err := other.Execute(context.Background(), 1, "printf '%s' \"${OC_ENV-unset}\"")
	if err != nil || strings.TrimSpace(r.Stdout) != "unset" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Open(context.Background(), "/this-directory-must-not-exist-opscairn"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestConcurrentCommandAndLifetimeLoss(t *testing.T) {
	dir := t.TempDir()
	lifetime, cancelLifetime := context.WithCancel(context.Background())
	defer cancelLifetime()
	s, err := Open(lifetime, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	finished := make(chan error, 1)
	go func() {
		_, err := s.Execute(context.Background(), 1, "printf ready > ready; exec sleep 20")
		finished <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture command did not start")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := s.Execute(context.Background(), 2, "touch concurrent"); !errors.Is(err, ErrBusy) {
		t.Fatal("concurrent state change admitted", err)
	}
	cancelLifetime()
	select {
	case err := <-finished:
		if !errors.Is(err, ErrLost) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lifetime cancellation failed to release the shell")
	}
	if _, err := os.Stat(filepath.Join(dir, "concurrent")); !os.IsNotExist(err) {
		t.Fatal("concurrent command executed")
	}
}
