package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"golang.org/x/sys/unix"
)

func testUpdater(t *testing.T, phase string) *serviceUpdater {
	t.Helper()
	dir := t.TempDir()
	u := &serviceUpdater{
		live:      filepath.Join(dir, "opscairn-agent"),
		candidate: filepath.Join(dir, ".opscairn-agent.candidate"),
		previous:  filepath.Join(dir, ".opscairn-agent.previous"),
		journal:   filepath.Join(dir, "update-state.json"),
		agentID:   "test-agent", digest: strings.Repeat("a", 64),
		options: &updateOptions{statePath: filepath.Join(dir, "agent-state.json")},
	}
	u.record = &updateRecord{Revision: 1, AgentID: u.agentID, Phase: phase, OldDigest: u.digest,
		Target: &agentv1.UpdateCommand{TaskId: "task", Attempt: "attempt", Instance: "old", Version: version, Commit: buildCommit,
			BinarySha256: strings.Repeat("b", 64), ExpiresUnix: time.Now().Add(time.Minute).Unix()}}
	if err := u.persist(); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestUpdateRestore(t *testing.T) {
	for _, tc := range []struct {
		phase     string
		newBinary bool
		want      string
	}{
		{"downloading", false, "failed"}, {"staged", false, "failed"}, {"trial", false, "rolled_back"},
		{"committing", false, "rolled_back"}, {"committing", true, "committed"}, {"committed", true, "committed"},
		{"committed", false, ""}, {"trial", true, ""}, {"downloading", true, ""},
	} {
		u := testUpdater(t, tc.phase)
		if tc.newBinary {
			u.digest = u.record.Target.BinarySha256
		}
		u.record = nil
		err := u.restore(u.live, updateHandoff{})
		if tc.want == "" {
			if err == nil {
				t.Errorf("accepted %s new=%v", tc.phase, tc.newBinary)
			}
			continue
		}
		if err != nil || u.record.Phase != tc.want || u.blocked() {
			t.Fatalf("%s new=%v: got %+v, %v", tc.phase, tc.newBinary, u.record, err)
		}
		if err := u.restore(u.live, updateHandoff{}); err != nil || u.record.Phase != tc.want {
			t.Fatal("recovery not durable", err)
		}
		msg := u.report()
		if msg.Commit != buildCommit || msg.BinarySha256 != u.digest || msg.TaskId != "task" || msg.Attempt != "attempt" {
			t.Fatal("incomplete receipt")
		}
	}
	u := testUpdater(t, "trial")
	u.agentID = "other"
	if err := u.restore(u.live, updateHandoff{}); err == nil {
		t.Fatal("restored foreign transaction")
	}
}

func TestUpdateCancelAndReceipt(t *testing.T) {
	u := testUpdater(t, "downloading")
	s := &updateSession{instance: "old"}
	cmd := &agentv1.UpdateCommand{Action: "cancel", TaskId: "task", Attempt: "another", Instance: s.instance}
	u.command(t.Context(), cmd, s)
	if !u.blocked() {
		t.Fatal("stale cancellation succeeded")
	}
	cmd.Attempt = "attempt"
	cmd.Instance = "another"
	u.command(t.Context(), cmd, s)
	if !u.blocked() {
		t.Fatal("stale instance succeeded")
	}
	cmd.Instance = s.instance
	cmd.Action = "receipt"
	u.command(t.Context(), cmd, s)
	if !u.blocked() {
		t.Fatal("premature receipt succeeded")
	}
	cmd.Action = "cancel"
	done := make(chan struct{})
	u.downloadCancel = func() { close(done) }
	u.downloadDone = done
	u.command(t.Context(), cmd, s)
	if u.blocked() || u.record != nil || u.downloadCancel != nil {
		t.Fatal("cancel did not drain transfer")
	}
	if _, err := os.Stat(u.journal); !os.IsNotExist(err) {
		t.Fatal("journal retained after cancel")
	}
	u = testUpdater(t, "downloading")
	u.disconnected()
	if u.blocked() || u.record.Reason != "download_interrupted" {
		t.Fatal("incomplete transfer not failed")
	}
	cmd.Action = "receipt"
	u.command(t.Context(), cmd, s)
	u.command(t.Context(), cmd, s)
	if u.record != nil || u.blocked() {
		t.Fatal("receipt failed to clear state")
	}
}

func TestUpdateServiceAndDisable(t *testing.T) {
	u := testUpdater(t, "staged")
	u.options.disabled = true
	if u.state() != "disabled" {
		t.Fatal("ignored local veto")
	}
	u.options.disabled = false
	dir := filepath.Dir(u.journal)
	if err := os.WriteFile(filepath.Join(dir, "disable-remote-update"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if u.state() != "disabled" {
		t.Fatal("ignored stored veto")
	}
	if os.Geteuid() != 0 {
		return
	}
	template := []byte("# OpsCairn service template: 2\n")
	fingerprint := fmt.Appendf(nil, "%x\n", sha256.Sum256(template))
	if err := os.WriteFile(filepath.Join(dir, "service-template.sha256"), fingerprint, 0600); err != nil {
		t.Fatal(err)
	}
	if !u.validTemplate(template) || u.validTemplate(append(template, 'X')) {
		t.Fatal("template digest mismatch")
	}
}

func TestUpdateLockHandoff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	lock, err := updateLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Dup(int(lock.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if _, err := updateLock(path, 0); err == nil {
		t.Fatal("lock released during handoff")
	}
	next, err := updateLock(path, fd)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
	final, err := updateLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	final.Close()
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := updateLock(path+".link", 0); err == nil {
		t.Fatal("followed symlink")
	}
}

func TestUpdateBusy(t *testing.T) {
	m := &executionManager{sessions: map[string]*executionShell{"open": {}}, management: map[string]*managementReceipt{}}
	if !m.busy() {
		t.Fatal("missed persistent shell")
	}
	m.sessions["open"].closed = true
	m.management["job"] = &managementReceipt{done: make(chan struct{})}
	if !m.busy() {
		t.Fatal("missed running job")
	}
	close(m.management["job"].done)
	if m.busy() {
		t.Fatal("completed job blocks upgrade")
	}
}

func TestUpdateBackup(t *testing.T) {
	u := testUpdater(t, "staged")
	if err := os.WriteFile(u.live, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := u.backup(); err == nil {
		t.Fatal("accepted mismatching installed digest")
	}
	u.digest, _ = fileDigest(u.live)
	if err := u.backup(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.candidate, []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(u.candidate, u.live); err != nil {
		t.Fatal(err)
	}
	if digest, err := fileDigest(u.previous); err != nil || digest != u.digest {
		t.Fatal("backup not retained")
	}
}

// Run the real pipe handshake in a separate process without invoking the
// service manager or writing to a system installation.
func TestUpdateGuard(t *testing.T) {
	if os.Getenv("OPSCAIRN_TEST_UPDATE_GUARD") == "1" {
		os.Args = append([]string{os.Args[0]}, os.Args[3:]...)
		runUpdateGuard()
		t.Fatal("guard was not invoked")
	}
	if os.Geteuid() != 0 || os.Getpid() == 1 {
		t.Skip("guard requires a root service process distinct from init")
	}
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPSCAIRN_TEST_AGENT_BINARY", helper)
	u := testUpdater(t, "trial")
	writeTestGuard(t, u.live)
	if err := u.armGuard(); err != nil {
		t.Fatal(err)
	}
	defer u.releaseGuard()
	if !guardAlive(u.guard) {
		t.Fatal("watchdog not ready")
	}
	u.releaseGuard()
	if u.guard != nil {
		t.Fatal("guard did not release")
	}
}

func writeTestGuard(t *testing.T, live string) {
	t.Helper()
	if err := os.WriteFile(live, []byte("#!/bin/sh\nexport OPSCAIRN_TEST_UPDATE_GUARD=1\nexec \"$OPSCAIRN_TEST_AGENT_BINARY\" -test.run=^TestUpdateGuard$ -- \"$@\" dummy\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

// Exercise the actual exec boundary in a subprocess. Neither the test
// runner nor a system service is replaced.
func TestUpdateProcessHandoff(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("guard requires root")
	}
	dir := os.Getenv("OPSCAIRN_TEST_HANDOFF_DIR")
	if dir == "" {
		helper, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), helper, "-test.run=^TestUpdateProcessHandoff$")
		cmd.Env = append(os.Environ(), "OPSCAIRN_TEST_HANDOFF_DIR="+t.TempDir(), "OPSCAIRN_TEST_AGENT_BINARY="+helper)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	handoff, err := readHandoff()
	if err != nil {
		t.Fatal(err)
	}
	installer := filepath.Join(dir, "installer")
	options := &updateOptions{statePath: filepath.Join(dir, "agent-state.json")}
	if handoff.pid != 0 {
		if strconv.Itoa(os.Getpid()) != os.Getenv("OPSCAIRN_TEST_OLD_PID") {
			t.Fatal("PID changed")
		}
		for _, path := range []string{installer, options.statePath + ".lock"} {
			if _, err := updateLock(path, 0); err == nil {
				t.Fatalf("%s was released early", path)
			}
		}
		for _, fd := range []int{handoff.identity, handoff.installer, handoff.pipe} {
			flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
			if err != nil || flags&unix.FD_CLOEXEC == 0 {
				t.Fatal("lock could leak to child")
			}
		}
	}
	release, err := options.acquireLock()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	lock, err := updateLock(installer, handoff.installer)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	u := &serviceUpdater{options: options, lock: lock, live: filepath.Join(dir, "agent"), candidate: os.Getenv("OPSCAIRN_TEST_AGENT_BINARY")}
	if handoff.pid != 0 {
		u.guardPID = handoff.pid
		u.guard = os.NewFile(uintptr(handoff.pipe), "guard")
		if !guardAlive(u.guard) {
			t.Fatal("lost watchdog")
		}
		u.releaseGuard()
		return
	}
	writeTestGuard(t, u.live)
	t.Setenv("OPSCAIRN_TEST_OLD_PID", strconv.Itoa(os.Getpid()))
	t.Fatal(u.switchProgram())
}
