package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDarwinUpdateWaitsForInstaller(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	u := &serviceUpdater{
		options: &updateOptions{statePath: filepath.Join(dir, "agent-state.json")},
		journal: filepath.Join(dir, "update-state.json"),
	}
	lock := filepath.Join(root, ".install.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	if f, err := u.lockUpdate(); err == nil {
		f.Close()
		t.Fatal("accepted update before installer finished")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	f, err := u.lockUpdate()
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestDarwinReleaseSelection(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged account")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "agent-state.json")
	active := filepath.Join(dir, "active-agent")
	check := func(want string) {
		t.Helper()
		got, err := activeDarwinProgram(state)
		if err != nil || got != want {
			t.Fatalf("got %q (%v), want %q", got, err, want)
		}
	}
	check(darwinEntry(state))
	if err := os.Symlink("/bin/echo", active); err != nil {
		t.Fatal(err)
	}
	if _, err := activeDarwinProgram(state); err == nil {
		t.Fatal("accepted symlink")
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(active, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	check(active)
	if err := manageDarwinRelease("save", state); err != nil {
		t.Fatal(err)
	}
	check(darwinEntry(state))
	if err := manageDarwinRelease("restore", state); err != nil {
		t.Fatal(err)
	}
	check(active)
	if err := os.WriteFile(filepath.Join(dir, "update-state.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := manageDarwinRelease("save", state); err == nil {
		t.Fatal("manual update raced unresolved task")
	}
}
