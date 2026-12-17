package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func runningExecutable() string {
	path, _ := os.Executable()
	return path
}

func ownedUpdateFile(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0122 != 0100 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1
}

func darwinEntry(state string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(state)), "opscairn-agent")
}

func activeDarwinProgram(state string) (string, error) {
	dir := filepath.Dir(state)
	if err := privateIdentityDirectory(dir); err != nil {
		return "", err
	}
	active := filepath.Join(dir, "active-agent")
	if _, err := os.Lstat(active); os.IsNotExist(err) {
		return darwinEntry(state), nil
	}
	if !ownedUpdateFile(active) {
		return "", errors.New("invalid active Agent")
	}
	return active, nil
}

// launchd always executes the installed entry under the job account. Never
// resolve a service-writable program from an administrator's invocation.
func startDarwinRelease() {
	if os.Geteuid() == 0 || len(os.Args) < 5 || len(os.Args) > 6 ||
		os.Args[1] != "-endpoint" || os.Args[3] != "-state" ||
		(len(os.Args) == 6 && os.Args[5] != "--disable-remote-update") {
		return
	}
	state := os.Args[4]
	if runningExecutable() != darwinEntry(state) || localInstallMethod(state) == "" {
		return
	}
	path, err := activeDarwinProgram(state)
	if err != nil {
		os.Exit(1)
	}
	if path != darwinEntry(state) {
		unix.Exec(path, os.Args, os.Environ())
		os.Exit(1)
	}
}

// Manual updates run this operation as the original job account. In particular,
// the root installer never executes, moves or overwrites a user-selected file.
func manageDarwinRelease(action, state string) error {
	if os.Geteuid() == 0 || privateIdentityDirectory(filepath.Dir(state)) != nil {
		return errors.New("invalid Agent service account")
	}
	dir := filepath.Dir(state)
	lock, err := updateLock(filepath.Join(dir, "update.lock"), 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := os.Lstat(filepath.Join(dir, "update-state.json")); !os.IsNotExist(err) {
		return errors.New("remote update pending")
	}
	active := filepath.Join(dir, "active-agent")
	saved := filepath.Join(dir, "manual-previous")
	switch action {
	case "version":
		path, err := activeDarwinProgram(state)
		if err != nil {
			return err
		}
		cmd := exec.Command(path, "-version")
		cmd.Stdout = os.Stdout
		return cmd.Run()
	case "save":
		if _, err := os.Lstat(saved); !os.IsNotExist(err) {
			return errors.New("manual recovery pending")
		}
		path, err := activeDarwinProgram(state)
		if err != nil || path != active {
			return err
		}
		return replaceIdentityFile(active, saved)
	case "restore", "finish":
		if _, err := os.Lstat(saved); os.IsNotExist(err) {
			return nil
		}
		if !ownedUpdateFile(saved) {
			return errors.New("invalid saved release")
		}
		if action == "finish" {
			return os.Remove(saved)
		}
		return replaceIdentityFile(saved, active)
	}
	return errors.New("invalid manual release action")
}

func guardAccountOK() bool                   { return os.Geteuid() != 0 }
func recoverService(string, int)             {} // launchd KeepAlive owns restarts.
func markTrial(string) error                 { return nil }
func (u *serviceUpdater) removeTrialMarker() {}

func (u *serviceUpdater) installerIdle() bool {
	_, err := os.Lstat(filepath.Join(filepath.Dir(darwinEntry(u.options.statePath)), ".install.lock"))
	return os.IsNotExist(err)
}

func (u *serviceUpdater) lockUpdate() (*os.File, error) {
	// launchd can reconnect before the installer finishes its startup check.
	if !u.installerIdle() {
		return nil, errors.New("installation in progress")
	}
	return updateLock(filepath.Join(filepath.Dir(u.journal), "update.lock"), 0)
}

func (u *serviceUpdater) validCandidate() bool { return ownedUpdateFile(u.candidate) }
func (u *serviceUpdater) commitPath() string {
	return filepath.Join(filepath.Dir(u.journal), "active-agent")
}

func (o *updateOptions) updater() remoteUpdater {
	if installMethod == "" {
		return nil
	}
	state, err := loadState(o.statePath)
	if err != nil {
		return nil
	}
	dir := filepath.Dir(o.statePath)
	u := &serviceUpdater{
		options: o, agentID: state.AgentID,
		candidate: filepath.Join(dir, ".opscairn-agent.candidate"),
		previous:  filepath.Join(dir, ".opscairn-agent.previous"),
		journal:   filepath.Join(dir, "update-state.json"),
	}
	h, err := readHandoff()
	os.Unsetenv(handoffEnv)
	path := runningExecutable()
	if err != nil || (path == u.candidate) != (h.pid != 0) {
		os.Exit(1)
	}
	u.live, err = activeDarwinProgram(o.statePath)
	if err == nil {
		u.digest, err = fileDigest(path)
	}
	if err != nil || u.restore(path, h) != nil {
		if h.pid != 0 {
			os.Exit(1)
		}
		u.invalid = true
		u.record = nil
	}
	return u
}

func (u *serviceUpdater) restore(path string, h updateHandoff) error {
	if h.pid == 0 && path != u.live {
		return errors.New("unexpected Agent executable")
	}
	_, err := privateIdentityFile(u.journal, false)
	if os.IsNotExist(err) && h.pid == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := os.ReadFile(u.journal)
	if err != nil {
		return err
	}
	r := new(updateRecord)
	if json.Unmarshal(data, r) != nil || r.Revision != 1 || r.AgentID != u.agentID || r.Method != installMethod ||
		r.Target == nil || r.Target.Os != "darwin" || r.Target.Arch != packageArch || r.Target.TaskId == "" ||
		r.Target.Attempt == "" || !digestOK(r.OldDigest, 32) || !digestOK(r.Target.BinarySha256, 32) {
		return errors.New("invalid update state")
	}
	u.record = r
	if h.pid == 0 {
		return u.reconcile()
	}
	old, err := fileDigest(u.live)
	if err != nil || old != r.OldDigest || r.Phase != "trial" || r.Target.Version != version ||
		r.Target.Commit != buildCommit || r.Target.BinarySha256 != u.digest || !u.validCandidate() || !u.ready() {
		return errors.New("candidate identity mismatch")
	}
	u.lock, err = updateLock(filepath.Join(filepath.Dir(u.journal), "update.lock"), h.installer)
	if err != nil {
		return err
	}
	u.guardPID = h.pid
	u.guard = os.NewFile(uintptr(h.pipe), "watchdog")
	return nil
}

func (u *serviceUpdater) state() string {
	if u.options.disabled {
		return "disabled"
	}
	if u.invalid || installMethod == "" || !digestOK(buildCommit, 20) || !updateVersion.MatchString(version) ||
		!digestOK(u.digest, 32) || privateIdentityDirectory(filepath.Dir(u.options.statePath)) != nil ||
		len(os.Args) != 5 || os.Args[1] != "-endpoint" || os.Args[2] == "" || os.Args[3] != "-state" || os.Args[4] != u.options.statePath {
		return "incompatible"
	}
	return "available"
}

func (u *serviceUpdater) ready() bool {
	return u.installerIdle() && u.state() == "available"
}

func platformStartup() {
	if len(os.Args) == 4 && os.Args[1] == "-internal-darwin-release" {
		if err := manageDarwinRelease(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	startDarwinRelease()
}

// Never add a hard link to the protected launchd entry.
func linkBackup(source, target string) error {
	if err := copyAgentBinary(source, target); err != nil {
		return err
	}
	return os.Chmod(target, 0700)
}
