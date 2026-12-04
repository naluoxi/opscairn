//go:build darwin || windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLostIdentityReplacement(t *testing.T) {
	const oldID = "cbdc7f5a-9540-4dae-bdf6-556b64f87c8b"
	const newID = "cc93f2e6-1ed7-43a1-9c65-93c8134526e4"
	const token = "fixture-token"

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "agent-state.json")
	files := certPathsFor(state)
	if err := os.WriteFile(files.Key, []byte("remaining"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := preflightReplacement(state, oldID, token); err == nil {
		t.Fatal("accepted a partial identity")
	}
	if content, err := os.ReadFile(files.Key); err != nil || string(content) != "remaining" {
		t.Fatal("changed remaining identity material", err)
	}
	if err := os.Remove(files.Key); err != nil {
		t.Fatal(err)
	}
	receipt := trustReceiptPath(state)
	if err := os.WriteFile(receipt, []byte("prior receipt"), 0600); err != nil {
		t.Fatal(err)
	}

	backup, err := beginReplacement(state, oldID, token)
	if err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(backup, filepath.Base(receipt))); err != nil || string(content) != "prior receipt" {
		t.Fatal("prior trust receipt was not preserved", err)
	}
	if _, err := os.Lstat(receipt); !os.IsNotExist(err) {
		t.Fatal("prior trust receipt still belongs to the live identity", err)
	}
	if err := preflightReplacement(state, oldID, token); err == nil {
		t.Fatal("accepted replay even with all four identity files missing")
	}
	if err := preflightReplacement(state, oldID, "fresh-token"); err != nil {
		t.Fatal("refused a new command for the same unconfirmed recovery", err)
	}
	if err := os.WriteFile(state, []byte(`{"agent_id":"`+newID+`","credential":"fixture"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := finishReplacement(state, oldID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := preflightReplacement(state, oldID, "fresh-token"); err == nil {
		t.Fatal("accepted the superseded identity after confirmed recovery")
	}
	if err := preflightReplacement(state, newID, "fresh-token"); err != nil {
		t.Fatal("refused a future recovery of the newly adopted identity", err)
	}
}
