//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type replacementAttempt struct {
	ExpectedOldID string    `json:"expected_old_agent_id"`
	TokenDigest   string    `json:"token_digest"`
	BackupPath    string    `json:"backup_path"`
	Phase         string    `json:"phase"`
	NewAgentID    string    `json:"new_agent_id,omitempty"`
	HadIdentity   bool      `json:"had_identity"`
	CreatedAt     time.Time `json:"created_at"`
}

func replacementMarker(statePath string) string { return statePath + ".replacement-attempt.json" }

func readReplacementAttempt(statePath string) (*replacementAttempt, error) {
	filename := replacementMarker(statePath)
	if _, err := privateIdentityFile(filename, false); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	raw, err := os.ReadFile(filename)
	if err != nil {
		return nil, errors.New("cannot read the recovery attempt record; re-enrollment was not attempted")
	}
	var attempt replacementAttempt
	if json.Unmarshal(raw, &attempt) != nil || attempt.ExpectedOldID == "" || len(attempt.TokenDigest) != 64 || attempt.BackupPath == "" {
		return nil, errors.New("recovery attempt record is corrupt; check the Panel binding and local identity files first")
	}
	return &attempt, nil
}

func checkLocalIdentity(statePath string) error {
	parts, _, err := inspectLocalIdentity(statePath)
	if err != nil {
		return err
	}
	if parts == 0 {
		if attempt, err := readReplacementAttempt(statePath); err != nil {
			return err
		} else if attempt != nil {
			return errors.New("recovery attempt already recorded; verify the new identity in Panel before issuing another command")
		}
	}
	return nil
}

func inAgentSystemdUnit(cgroups string) bool {
	const unit = "/system.slice/opscairn-agent.service"
	for line := range strings.SplitSeq(cgroups, "\n") {
		hierarchy, rest, _ := strings.Cut(line, ":")
		controllers, path, _ := strings.Cut(rest, ":")
		if path == unit && (controllers == "name=systemd" || (hierarchy == "0" && controllers == "")) {
			return true
		}
	}
	return false
}

func localInstallMethod(statePath string) string {
	const standardState = "/var/lib/opscairn-agent/agent-state.json"
	const openWrtState = "/etc/opscairn-agent/agent-state.json"
	if statePath != standardState && statePath != openWrtState {
		return ""
	}
	executable, err := os.Executable()
	if err != nil || filepath.Base(executable) != "opscairn-agent" ||
		filepath.Dir(filepath.Dir(executable)) != "/usr/local/lib/opscairn-agent" {
		return ""
	}
	init, err := os.Readlink("/proc/1/exe")
	if err != nil {
		return ""
	}
	method := os.Getenv("OPSCAIRN_LINUX_INSTALL_METHOD")
	initName := filepath.Base(init)
	if method == "linux-procd" && initName == "procd" && statePath == openWrtState {
		return method
	}
	if statePath != standardState {
		return ""
	}
	switch {
	case initName == "systemd":
		cgroups, err := os.ReadFile("/proc/self/cgroup")
		if err == nil && inAgentSystemdUnit(string(cgroups)) {
			return "linux-systemd"
		}
		return ""
	case method == "linux-openrc" && (initName == "openrc-init" || initName == "init" || initName == "busybox" || initName == "busybox.static"):
		return method
	case method == "linux-sysvinit" && initName == "init":
		return method
	case method == "linux-busybox-init" && (initName == "busybox" || initName == "busybox.static"):
		return method
	default:
		return ""
	}
}

func preflightReplacement(statePath, expectedOldID, token string) error {
	id, err := uuid.Parse(expectedOldID)
	if err != nil || id.String() != expectedOldID || id == uuid.Nil || token == "" {
		return errors.New("recovery requires the exact previous Agent ID and a newly issued one-time token")
	}
	_, state, err := inspectLocalIdentity(statePath)
	if err != nil {
		return err
	}
	if state != nil && state.AgentID != expectedOldID {
		return errors.New("local Agent ID does not match the identity to replace; the service was not stopped and the identity was not overwritten")
	}
	attempt, err := readReplacementAttempt(statePath)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(token))
	if attempt != nil && attempt.TokenDigest == hex.EncodeToString(digest[:]) {
		return errors.New("this recovery command has already been attempted and the token may have been used; check Panel and the backup before issuing a new command")
	}
	return nil
}

func copyPrivateIdentity(source, target string) error {
	before, err := privateIdentityFile(source, false)
	if err != nil {
		return err
	}
	fd, err := syscall.Open(source, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), "private identity material")
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return errors.New("身份文件在备份前发生变化；未移开身份")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	if err != nil || len(raw) > 1024*1024 {
		return errors.New("身份备份读取失败；未移开身份")
	}
	defer clear(raw)
	return atomicIdentityFile(target, raw)
}

func saveReplacementAttempt(statePath string, attempt *replacementAttempt) error {
	raw, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	return atomicIdentityFile(replacementMarker(statePath), raw)
}

// beginReplacement runs only while main holds the same identity lock used by
// the long-running Agent. All copies are durable before any original is moved.
func beginReplacement(statePath, expectedOldID, token string) (string, error) {
	if err := preflightReplacement(statePath, expectedOldID, token); err != nil {
		return "", err
	}
	parts, _, err := inspectLocalIdentity(statePath)
	if err != nil {
		return "", err
	}
	root := filepath.Join(filepath.Dir(statePath), "identity-backups")
	if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
		return "", errors.New("无法创建私密身份备份目录；未移开身份")
	}
	if err := privateIdentityDirectory(root); err != nil {
		return "", err
	}
	backup, err := os.MkdirTemp(root, expectedOldID+"-")
	if err != nil {
		return "", errors.New("无法创建私密身份备份；未移开身份")
	}
	var files []string
	if parts == 4 {
		files = identityFiles(statePath)
	}
	if _, err := os.Lstat(trustReceiptPath(statePath)); err == nil {
		files = append(files, trustReceiptPath(statePath))
	} else if !os.IsNotExist(err) {
		return backup, err
	}
	for _, filename := range files {
		if err := copyPrivateIdentity(filename, filepath.Join(backup, filepath.Base(filename))); err != nil {
			return backup, err
		}
	}
	if previous, err := readReplacementAttempt(statePath); err != nil {
		return backup, err
	} else if previous != nil {
		if err := copyPrivateIdentity(replacementMarker(statePath), filepath.Join(backup, "previous-attempt.json")); err != nil {
			return backup, err
		}
	}
	digest := sha256.Sum256([]byte(token))
	attempt := &replacementAttempt{ExpectedOldID: expectedOldID, TokenDigest: hex.EncodeToString(digest[:]), BackupPath: backup, Phase: "prepared", HadIdentity: parts == 4, CreatedAt: time.Now().UTC()}
	manifest, _ := json.Marshal(attempt)
	if err := atomicIdentityFile(filepath.Join(backup, "replacement.json"), manifest); err != nil {
		return backup, err
	}
	if err := saveReplacementAttempt(statePath, attempt); err != nil {
		return backup, err
	}
	// Persist the new backup directory entry before moving any original into it.
	rootFile, err := os.Open(root)
	if err != nil {
		return backup, err
	}
	err = rootFile.Sync()
	rootFile.Close()
	if err != nil {
		return backup, err
	}
	for _, filename := range files {
		if _, err := privateIdentityFile(filename, false); err != nil {
			return backup, err
		}
		if err := os.Rename(filename, filepath.Join(backup, filepath.Base(filename))); err != nil {
			return backup, errors.New("身份移开未完成；私密备份已保留，请核实，勿重复注册")
		}
	}
	for _, directory := range []string{backup, filepath.Dir(statePath)} {
		file, err := os.Open(directory)
		if err != nil {
			return backup, err
		}
		err = file.Sync()
		file.Close()
		if err != nil {
			return backup, err
		}
	}
	attempt.Phase = "registration_started"
	return backup, saveReplacementAttempt(statePath, attempt)
}

func finishReplacement(statePath, expectedOldID string) error {
	parts, state, err := inspectLocalIdentity(statePath)
	if err != nil || parts != 4 || state == nil || state.AgentID == expectedOldID {
		return errors.New("the new identity was not fully saved; the backup and current files were retained. Check Panel before enrolling again")
	}
	attempt, err := readReplacementAttempt(statePath)
	if err != nil || attempt == nil || attempt.ExpectedOldID != expectedOldID {
		return errors.New("cannot complete the recovery record; current identity files were retained. Check Panel")
	}
	attempt.Phase, attempt.NewAgentID = "identity_saved", state.AgentID
	return saveReplacementAttempt(statePath, attempt)
}
