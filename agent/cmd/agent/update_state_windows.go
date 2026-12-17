package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

const windowsServiceName = "OpsCairnAgent"
const windowsMethod = "windows-service"

var (
	serviceArgs       []string
	serviceSwitch     = make(chan struct{}, 1)
	errWindowsInstall = errors.New("unrecognized Windows Agent installation")
)

type platformUpdate struct{}

// Starting the watchdog requires the service-specific SID. Other services
// sharing the LocalService account must not be able to supply a replacement.
func windowsServiceToken() bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !user.User.Sid.IsWellKnown(windows.WinLocalServiceSid) {
		return false
	}
	sid, _, _, err := windows.LookupSID("", "NT SERVICE\\"+windowsServiceName)
	if err != nil {
		return false
	}
	member, err := windows.Token(0).IsMember(sid)
	return err == nil && member
}

func updateService() (*mgr.Service, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(scm)
	name, _ := windows.UTF16PtrFromString(windowsServiceName)
	handle, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG|windows.SERVICE_START)
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: windowsServiceName, Handle: handle}, nil
}

func windowsRoot() string {
	return filepath.Join(os.Getenv("ProgramFiles"), windowsServiceName)
}

func windowsUpdatePaths() *serviceUpdater {
	dir := filepath.Join(windowsRoot(), "bin")
	return &serviceUpdater{
		live:      filepath.Join(dir, "opscairn-agent.exe"),
		previous:  filepath.Join(dir, "previous.exe"),
		candidate: filepath.Join(dir, "candidate.exe"),
		journal:   filepath.Join(dir, "update-state.json"),
	}
}

func plainWindowsItem(path string, dir bool) bool {
	attrs, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	bits, err := windows.GetFileAttributes(attrs)
	return err == nil && bits&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 && (bits&windows.FILE_ATTRIBUTE_DIRECTORY != 0) == dir
}

func localInstallMethod(statePath string) string {
	if len(serviceArgs) == 0 || !strings.EqualFold(serviceArgs[0], windowsServiceName) || !windowsServiceToken() {
		return ""
	}
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(exe, windowsUpdatePaths().live) || !strings.EqualFold(statePath, filepath.Join(windowsRoot(), "state", "agent-state.json")) {
		return ""
	}
	if len(os.Args) < 5 || len(os.Args) > 6 || os.Args[1] != "-endpoint" || os.Args[3] != "-state" || os.Args[4] != statePath || len(os.Args) == 6 && os.Args[5] != "--disable-remote-update" {
		return ""
	}
	svc, err := updateService()
	if err != nil {
		return ""
	}
	defer svc.Close()
	config, err := svc.Config()
	expected := fmt.Sprintf(`"%s" -windows-service %s -endpoint "%s" -state "%s"`, exe, windowsServiceName, os.Args[2], statePath)
	if len(os.Args) == 6 {
		expected += " --disable-remote-update"
	}
	if err != nil || config.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS || config.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED || !strings.EqualFold(config.ServiceStartName, `NT AUTHORITY\LocalService`) || !strings.EqualFold(config.BinaryPathName, expected) {
		return ""
	}
	return windowsMethod
}

func checkUpdateIdentity(statePath, expectedID string) error {
	s, err := loadState(statePath)
	if err != nil || s.AgentID != expectedID || s.Credential == "" {
		return errWindowsInstall
	}
	return nil
}

func (o *updateOptions) acquireLock() (func(), error) { return acquireIdentityLock(o.statePath) }

func (o *updateOptions) updater() remoteUpdater {
	u := windowsUpdatePaths()
	if installMethod != windowsMethod {
		if len(serviceArgs) > 1 && serviceArgs[1] == "trial" {
			os.Exit(1)
		}
		return nil
	}
	u.options = o
	state, err := loadState(o.statePath)
	if err != nil {
		return nil
	}
	u.agentID = state.AgentID
	u.digest, err = fileDigest(u.live)
	if err != nil || u.restoreWindows() != nil {
		if len(serviceArgs) > 1 && serviceArgs[1] == "trial" {
			os.Exit(1)
		}
		u.record = nil
		u.invalid = true
	}
	if !u.invalid && (u.record == nil || u.record.Phase != "trial") {
		if u.saveBuild() != nil {
			u.invalid = true
		}
	}
	return u
}

// Administrative installers compare this observation with the executable's
// digest. They never run a service-writable program as Administrator.
func (u *serviceUpdater) saveBuild() error {
	return atomicIdentityFile(filepath.Join(filepath.Dir(u.live), "installed.txt"), []byte(version+" "+u.digest))
}

func (u *serviceUpdater) loadWindowsRecord() error {
	if !plainWindowsItem(u.journal, false) {
		return errWindowsInstall
	}
	data, err := os.ReadFile(u.journal)
	if err != nil {
		return err
	}
	r := new(updateRecord)
	if json.Unmarshal(data, r) != nil || r.Revision != 1 || r.Method != windowsMethod || r.Target == nil ||
		r.Target.TaskId == "" || r.Target.Attempt == "" || r.Target.Os != "windows" || r.Target.Arch != packageArch ||
		!digestOK(r.OldDigest, 32) || !digestOK(r.Target.BinarySha256, 32) || r.OldDigest == r.Target.BinarySha256 ||
		checkUpdateIdentity(filepath.Join(windowsRoot(), "state", "agent-state.json"), r.AgentID) != nil {
		return errWindowsInstall
	}
	u.record = r
	return nil
}

func (u *serviceUpdater) restoreWindows() error {
	if _, err := os.Lstat(u.journal); os.IsNotExist(err) && len(serviceArgs) == 1 {
		return nil
	}
	if err := u.loadWindowsRecord(); err != nil {
		return err
	}
	r := u.record
	if u.digest == r.OldDigest && version == r.Target.FromVersion {
		switch r.Phase {
		case "trial":
			r.Phase, r.Reason = "rolled_back", "trial_interrupted"
		case "downloading", "staged":
			r.Phase, r.Reason = "failed", "download_interrupted"
		case "rolled_back", "failed":
			return nil
		default:
			return errWindowsInstall
		}
		return u.persist()
	}
	if u.digest != r.Target.BinarySha256 || version != r.Target.Version || buildCommit != r.Target.Commit {
		return errWindowsInstall
	}
	if r.Phase == "committed" {
		return nil
	}
	if r.Phase != "trial" {
		return errWindowsInstall
	}
	if len(serviceArgs) == 4 && serviceArgs[1] == "trial" && serviceArgs[2] == r.Target.Attempt {
		u.guardPID, _ = strconv.Atoi(serviceArgs[3])
		if u.ready() && u.windowsGuardAlive() {
			u.holdRenewal()
			return nil
		}
	} else if len(serviceArgs) == 1 {
		// A reboot interrupted the trial. Restart through the previous verified
		// image, never treat a normal SCM start as the commit permit.
		lock, err := u.lockUpdate()
		if err == nil {
			u.lock = lock
			if u.switchProgram() == nil {
				os.Exit(0)
			}
			lock.Close()
		}
	}
	os.Exit(1)
	return errWindowsInstall
}

func (u *serviceUpdater) state() string {
	if u.options.disabled {
		return "disabled"
	}
	if u.invalid || installMethod != windowsMethod || !digestOK(buildCommit, 20) || !updateVersion.MatchString(version) ||
		!digestOK(u.digest, 32) || !plainWindowsItem(windowsRoot(), true) || !plainWindowsItem(filepath.Dir(u.live), true) || !plainWindowsItem(u.live, false) || !plainWindowsItem(filepath.Dir(u.options.statePath), true) {
		return "incompatible"
	}
	return "available"
}

func (u *serviceUpdater) ready() bool {
	return u.state() == "available" && localInstallMethod(u.options.statePath) == windowsMethod
}

func (u *serviceUpdater) validCandidate() bool { return plainWindowsItem(u.candidate, false) }

func (u *serviceUpdater) lockUpdate() (*os.File, error) {
	path := filepath.Join(windowsRoot(), ".opscairn-update.lock")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	lock, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(lock), path), nil
}

func (u *serviceUpdater) removeTrialMarker() { os.Remove(u.journal + ".stop") }

func (u *serviceUpdater) cleanupRecovered() {
	if u.lock == nil {
		if lock, err := u.lockUpdate(); err == nil {
			defer lock.Close()
			os.Remove(u.candidate)
			u.removeTrialMarker()
		}
	}
}

func (u *serviceUpdater) expireBackup() {
	if lock, err := u.lockUpdate(); err == nil {
		defer lock.Close()
		if info, err := os.Lstat(u.previous); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
			os.Remove(u.previous)
		}
	}
}

func (u *serviceUpdater) commit(ctx context.Context, cmd *agentv1.UpdateCommand) {
	if !u.ready() || !matchesWindowsBinary(u.live, u.record.Target.BinarySha256) || !matchesWindowsBinary(u.previous, u.record.OldDigest) || !u.windowsGuardAlive() || ctx.Err() != nil || cmd.ExpiresUnix <= time.Now().Unix() {
		os.Exit(1)
	}
	u.record.Phase = "committed"
	if u.persist() != nil {
		os.Exit(1)
	}
	if u.saveBuild() != nil {
		u.invalid = true
	}
	u.release()
}
