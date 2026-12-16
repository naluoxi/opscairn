package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

// No remote paths or shell arguments are used during recovery. Recover only
// a transaction bound to this host's enrolled identity and the actual files.
type updateRecord struct {
	Revision  int                    `json:"revision"`
	AgentID   string                 `json:"agent_id"`
	Method    string                 `json:"method"`
	OldDigest string                 `json:"old_sha256"`
	Target    *agentv1.UpdateCommand `json:"target"`
	Phase     string                 `json:"phase"`
	Reason    string                 `json:"reason,omitempty"`
}

type linuxUpdater struct {
	cleanupAt                          time.Time
	options                            *updateOptions
	live, candidate, previous, journal string
	agentID, digest                    string
	record                             *updateRecord
	invalid                            bool
	lock, guard                        *os.File
	guardPID                           int
	seq                                uint64
	received                           int64
	downloadCancel                     context.CancelFunc
	downloadDone                       chan struct{}
	renewalHeld                        bool
}

func (o *updateOptions) updater() remoteUpdater {
	path, _ := os.Executable()
	dir := filepath.Dir(path)
	state, err := loadState(o.statePath)
	if err != nil {
		return nil
	}
	u := &linuxUpdater{
		options:   o,
		agentID:   state.AgentID,
		live:      filepath.Join(dir, "opscairn-agent"),
		candidate: filepath.Join(dir, ".opscairn-agent.candidate"),
		previous:  filepath.Join(dir, ".opscairn-agent.previous"),
		journal:   filepath.Join(filepath.Dir(o.statePath), "update-state.json"),
	}
	h, err := readHandoff()
	os.Unsetenv(handoffEnv)
	trial := h.pid != 0
	if err != nil || (trial && path != u.candidate) {
		os.Exit(1)
	}
	if installMethod == "" && !trial {
		return u
	}
	u.digest, err = fileDigest("/proc/self/exe")
	if err != nil || u.restore(path, h) != nil {
		if trial {
			os.Exit(1)
		}
		u.invalid = true
		u.record = nil
	}
	return u
}

func (u *linuxUpdater) persist() error {
	content, err := json.Marshal(u.record)
	if err != nil {
		return err
	}
	return atomicIdentityFile(u.journal, content)
}

func (u *linuxUpdater) restore(path string, h updateHandoff) error {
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
	if json.Unmarshal(data, r) != nil || r.Revision != 1 || r.AgentID != u.agentID || r.Target == nil || r.Target.TaskId == "" ||
		r.Target.Attempt == "" || !digestOK(r.OldDigest, 32) || !digestOK(r.Target.BinarySha256, 32) {
		return errors.New("invalid update state")
	}
	u.record = r
	if h.pid != 0 {
		if path != u.candidate || r.Phase != "trial" || r.Target.BinarySha256 != u.digest || r.Target.Version != version ||
			r.Target.Commit != buildCommit || filepath.Dir(filepath.Dir(path)) != "/usr/local/lib/opscairn-agent" {
			return errors.New("candidate identity mismatch")
		}
		if digest, err := fileDigest(u.live); err != nil || digest != r.OldDigest {
			return errors.New("previous binary changed")
		}
		installMethod = r.Method
		u.lock, err = updateLock(updateLockPath(), h.installer)
		if err != nil {
			return err
		}
		u.guardPID = h.pid
		u.guard = os.NewFile(uintptr(h.pipe), "watchdog")
		if !u.ready() {
			return errors.New("update disabled during trial")
		}
		u.holdRenewal()
		return nil
	}
	switch u.digest {
	case r.OldDigest:
		switch r.Phase {
		case "trial", "committing":
			r.Phase, r.Reason = "rolled_back", "trial_interrupted"
		case "staged", "downloading":
			r.Phase, r.Reason = "failed", "download_interrupted"
		case "rolled_back", "failed":
			return nil
		default:
			return errors.New("unexpected previous binary")
		}
	case r.Target.BinarySha256:
		if version != r.Target.Version || buildCommit != r.Target.Commit ||
			(r.Phase != "committing" && r.Phase != "committed") {
			return errors.New("unconfirmed update")
		}
		if r.Phase == "committing" {
			u.touchBackup()
		}
		r.Phase, r.Reason = "committed", ""
	default:
		return errors.New("unrecognized binary")
	}
	return u.persist()
}

func rootManaged(path string, dir bool) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm()&0022 != 0 || (!dir && !info.Mode().IsRegular()) || (dir && !info.IsDir()) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0
}

func (u *linuxUpdater) state() string {
	disabled := filepath.Join(filepath.Dir(u.options.statePath), "disable-remote-update")
	if _, err := os.Lstat(disabled); u.options.disabled || !os.IsNotExist(err) {
		return "disabled"
	}
	if u.invalid || os.Geteuid() != 0 || installMethod == "" || !digestOK(buildCommit, 20) ||
		!updateVersion.MatchString(version) || !digestOK(u.digest, 32) ||
		filepath.Dir(filepath.Dir(u.live)) != "/usr/local/lib/opscairn-agent" ||
		!rootManaged(u.live, false) || !rootManaged(filepath.Dir(u.live), true) ||
		!rootManaged(filepath.Dir(filepath.Dir(u.live)), true) ||
		privateIdentityDirectory(filepath.Dir(u.options.statePath)) != nil || !u.managedService() {
		return "incompatible"
	}
	return "available"
}

func openRCOverride(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return !os.IsNotExist(err)
	}
	for _, entry := range entries {
		if entry.Name() == "opscairn-agent" || strings.HasPrefix(entry.Name(), "opscairn-agent.") {
			return true
		}
	}
	return false
}

func (u *linuxUpdater) managedService() bool {
	unit := "/etc/init.d/opscairn-agent"
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	switch installMethod {
	case "linux-systemd":
		unit = "/etc/systemd/system/opscairn-agent.service"
		p, err := exec.CommandContext(ctx, "systemctl", "show", "-p", "MainPID", "-p", "FragmentPath", "-p", "DropInPaths", "opscairn-agent.service").Output()
		if err != nil {
			return false
		}
		values := map[string]string{}
		for line := range strings.SplitSeq(string(p), "\n") {
			k, v, _ := strings.Cut(line, "=")
			values[k] = v
		}
		if values["MainPID"] != strconv.Itoa(os.Getpid()) || values["FragmentPath"] != unit || values["DropInPaths"] != "" {
			return false
		}
	case "linux-procd":
		p, err := exec.CommandContext(ctx, "ubus", "-t", "2", "call", "service", "list", `{"name":"opscairn-agent"}`).Output()
		var services map[string]struct {
			Instances map[string]struct {
				PID     int
				Running bool
			}
		}
		if err != nil || json.Unmarshal(p, &services) != nil {
			return false
		}
		instance := services["opscairn-agent"].Instances["agent"]
		if !instance.Running || instance.PID != os.Getpid() {
			return false
		}
	case "linux-busybox-init", "linux-sysvinit", "linux-openrc":
		if installMethod == "linux-openrc" && openRCOverride("/etc/conf.d") {
			return false
		}
		if installMethod == "linux-busybox-init" {
			unit = "/etc/init.d/S90opscairn-agent"
		}
		if !pidMatches(pidfile(installMethod), os.Getpid()) {
			return false
		}
		if _, err := os.Lstat(stopMarker); !os.IsNotExist(err) {
			return false
		}
	default:
		return false
	}
	if !rootManaged(unit, false) {
		return false
	}
	body, err := os.ReadFile(unit)
	if err != nil || !bytes.Contains(body, []byte("# OpsCairn service template: 2\n")) {
		return false
	}
	return u.validTemplate(body) && u.serviceArguments(body, os.Args[1:])
}

// Only the installer's endpoint and state flags are supported. In
// particular, never pass registration arguments into a watchdog process.
func (u *linuxUpdater) serviceArguments(body []byte, args []string) bool {
	if len(args) != 4 || args[0] != "--endpoint" || args[1] == "" || args[2] != "--state" || args[3] != u.options.statePath || bytes.Contains(body, []byte("--disable-remote-update")) {
		return false
	}
	if installMethod == "linux-systemd" {
		return bytes.Contains(body, []byte("\nExecStart="+u.live+" "+strings.Join(args, " ")+"\n"))
	}
	return bytes.Contains(body, []byte("\nagent_binary='"+u.live+"'\n")) && bytes.Contains(body, []byte("\nendpoint='"+args[1]+"'\n"))
}

func (u *linuxUpdater) validTemplate(body []byte) bool {
	path := filepath.Join(filepath.Dir(u.options.statePath), "service-template.sha256")
	if !rootManaged(path, false) {
		return false
	}
	digest := sha256.Sum256(body)
	expected, err := os.ReadFile(path)
	return err == nil && string(expected) == hex.EncodeToString(digest[:])+"\n"
}

// The installer starts the service before retiring its migration journal.
// Advertise support on the first hello, but never act on an unfinished migration.
func (u *linuxUpdater) ready() bool {
	_, err := os.Lstat(filepath.Join(filepath.Dir(u.options.statePath), ".service-update"))
	return os.IsNotExist(err) && u.state() == "available"
}

func (u *linuxUpdater) touchBackup() {
	// A hard link inherits the original installation time. Retain the old
	// version for a full observation window starting at the actual commit.
	if rootManaged(u.previous, false) {
		now := time.Now()
		_ = os.Chtimes(u.previous, now, now)
	}
}

func (u *linuxUpdater) backup() error {
	tmp, err := os.CreateTemp(filepath.Dir(u.live), ".opscairn-backup-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	tmp.Close()
	if err = os.Remove(name); err != nil {
		return err
	}
	defer os.Remove(name)
	if err = os.Link(u.live, name); err != nil {
		if err = copyAgentBinary(u.live, name); err != nil {
			return err
		}
		if err = os.Chmod(name, 0755); err != nil {
			return err
		}
	}
	if digest, err := fileDigest(name); err != nil || digest != u.digest {
		return errors.New("backup checksum mismatch")
	}
	return replaceIdentityFile(name, u.previous)
}

func (u *linuxUpdater) holdRenewal() {
	u.options.renewal.Lock()
	u.renewalHeld = true
}

func (u *linuxUpdater) release() {
	if u.downloadCancel != nil {
		u.downloadCancel()
		<-u.downloadDone
		u.downloadCancel = nil
	}
	if u.lock != nil {
		if pidfile(installMethod) != "" {
			os.Remove(trialMarker)
		}
		os.Remove(u.candidate)
		u.lock.Close()
		u.lock = nil
	}
	if u.renewalHeld {
		u.options.renewal.Unlock()
		u.renewalHeld = false
	}
}

func copyAgentBinary(source, dest string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err = io.Copy(out, src); err != nil {
		return err
	}
	return out.Sync()
}

// A crash drops the installer lock. Reacquire it before cleaning a
// rejected candidate so a concurrent manual installation wins.
func (u *linuxUpdater) cleanupRecovered() {
	if u.lock != nil || (u.record.Phase != "rolled_back" && u.record.Phase != "failed") ||
		!rootManaged(u.candidate, false) {
		return
	}
	lock, err := updateLock(updateLockPath(), 0)
	if err != nil {
		return
	}
	defer lock.Close()
	if pidfile(installMethod) != "" {
		os.Remove(trialMarker)
	}
	os.Remove(u.candidate)
}

func (u *linuxUpdater) expireBackup() {
	if !rootManaged(u.previous, false) {
		return
	}
	lock, err := updateLock(updateLockPath(), 0)
	if err != nil {
		return
	}
	defer lock.Close()
	if _, err := os.Lstat(u.journal); !os.IsNotExist(err) {
		return
	}
	info, err := os.Lstat(u.previous)
	if err == nil && time.Since(info.ModTime()) >= 24*time.Hour {
		os.Remove(u.previous)
	}
}
