package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func windowsUpdateFixture(t *testing.T) *serviceUpdater {
	t.Helper()
	t.Setenv("ProgramFiles", t.TempDir())
	u := windowsUpdatePaths()
	statePath := filepath.Join(windowsRoot(), "state", "agent-state.json")
	u.options = &updateOptions{statePath: statePath}
	for _, dir := range []string{filepath.Dir(u.live), filepath.Dir(statePath)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	u.agentID = "test"
	if err := saveState(statePath, &agentState{AgentID: u.agentID, Credential: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.live, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	if u.digest, err = fileDigest(u.live); err != nil {
		t.Fatal(err)
	}
	u.record = &updateRecord{
		Revision: 1, AgentID: u.agentID, Method: windowsMethod, OldDigest: u.digest, Phase: "trial",
		Target: &agentv1.UpdateCommand{Os: "windows", Arch: packageArch, Attempt: "attempt", TaskId: "task",
			FromVersion: version, Version: "v9.0.0", BinarySha256: strings.Repeat("c", 64)},
	}
	return u
}

func TestWindowsUpdateRestore(t *testing.T) {
	for _, tt := range []struct{ phase, want string }{
		{"downloading", "failed"}, {"staged", "failed"}, {"trial", "rolled_back"}, {"committed", ""},
	} {
		t.Run(tt.phase, func(t *testing.T) {
			u := windowsUpdateFixture(t)
			u.record.Phase = tt.phase
			if err := u.persist(); err != nil {
				t.Fatal(err)
			}
			u.record = nil
			err := u.restoreWindows()
			if tt.want == "" {
				if err == nil {
					t.Fatal("old image acknowledged a committed update")
				}
				return
			}
			if err != nil || u.record.Phase != tt.want {
				t.Fatalf("restore %v: %v", u.record, err)
			}
			if err := u.loadWindowsRecord(); err != nil || u.record.Phase != tt.want {
				t.Fatal("outcome not persisted")
			}
		})
	}
}

func TestWindowsUpdateIdentityAndLock(t *testing.T) {
	u := windowsUpdateFixture(t)
	if localInstallMethod(u.options.statePath) != "" {
		t.Fatal("manual process reported Windows service")
	}
	u.options.disabled = true
	if u.state() != "disabled" {
		t.Fatal("local policy ignored")
	}
	u.record.AgentID = "another"
	if err := u.persist(); err != nil {
		t.Fatal(err)
	}
	if err := u.restoreWindows(); err == nil {
		t.Fatal("accepted another identity")
	}
	path := filepath.Join(windowsRoot(), ".opscairn-update.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	lock, err := u.lockUpdate()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if f, err := os.OpenFile(path, os.O_WRONLY, 0600); err == nil {
		f.Close()
		t.Fatal("parallel manual update admitted")
	}
}

func TestWindowsUpdateBackup(t *testing.T) {
	u := windowsUpdateFixture(t)
	if err := u.backup(); err != nil {
		t.Fatal(err)
	}
	if !matchesWindowsBinary(u.previous, u.digest) {
		t.Fatal("backup mismatch")
	}
	if err := os.WriteFile(u.live, []byte("trial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := copyWindowsImage(u.previous, u.live, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted invalid backup")
	}
	if matchesWindowsBinary(u.live, u.digest) {
		t.Fatal("failed validation changed live file")
	}
	if err := copyWindowsImage(u.previous, u.live, u.digest); err != nil {
		t.Fatal(err)
	}
	if !matchesWindowsBinary(u.live, u.digest) {
		t.Fatal("old image not restored")
	}
}
