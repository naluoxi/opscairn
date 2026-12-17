package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const windowsGuardFlag = "--internal-update-guard"

func matchesWindowsBinary(path, digest string) bool {
	if !plainWindowsItem(path, false) {
		return false
	}
	d, err := fileDigest(path)
	return err == nil && d == digest
}

// Copy through a new file. During rollback the previous image is itself
// running as the temporary watchdog, so it cannot be moved into place.
func copyWindowsImage(source, dest, digest string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	file, err := os.CreateTemp(filepath.Dir(dest), ".opscairn-image-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	defer file.Close()
	if _, err = io.Copy(file, src); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if !matchesWindowsBinary(name, digest) {
		return errWindowsInstall
	}
	return replaceIdentityFile(name, dest)
}

func (u *serviceUpdater) backup() error {
	return copyWindowsImage(u.live, u.previous, u.digest)
}

func markWindowsStop() {
	if len(serviceArgs) == 0 || !windowsServiceToken() {
		return
	}
	u := windowsUpdatePaths()
	if u.loadWindowsRecord() == nil && u.record.Phase == "trial" {
		_ = atomicIdentityFile(u.journal+".stop", []byte(u.record.Target.Attempt))
	}
}

func (u *serviceUpdater) stopRequested() bool {
	b, err := os.ReadFile(u.journal + ".stop")
	return err == nil && string(b) == u.record.Target.Attempt
}

func windowsProcess(pid uint32, path string, access uint32) (windows.Handle, error) {
	h, err := windows.OpenProcess(access|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, err
	}
	name := make([]uint16, 32768)
	n := uint32(len(name))
	if windows.QueryFullProcessImageName(h, 0, &name[0], &n) != nil || !strings.EqualFold(windows.UTF16ToString(name[:n]), path) {
		windows.CloseHandle(h)
		return 0, errWindowsInstall
	}
	return h, nil
}

func (u *serviceUpdater) windowsGuardAlive() bool {
	h, err := windowsProcess(uint32(u.guardPID), u.previous, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	status, err := windows.WaitForSingleObject(h, 0)
	return err == nil && status == uint32(windows.WAIT_TIMEOUT)
}

func (u *serviceUpdater) switchProgram() error {
	if !matchesWindowsBinary(u.previous, u.record.OldDigest) {
		return errWindowsInstall
	}
	// Transfer the exclusive installer handle to the watchdog before giving up
	// the SCM slot. The old Agent retains its identity lock until shutdown.
	var lock windows.Handle
	current := windows.CurrentProcess()
	if err := windows.DuplicateHandle(current, windows.Handle(u.lock.Fd()), current, &lock, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return err
	}
	defer windows.CloseHandle(lock)
	child := exec.Command(u.previous, windowsGuardFlag, strconv.Itoa(os.Getpid()), u.record.Target.Attempt)
	child.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(lock)}}
	pipe, err := child.StdoutPipe()
	if err != nil {
		return err
	}
	defer pipe.Close()
	if err = child.Start(); err != nil {
		return err
	}
	ready := make(chan bool, 1)
	go func() {
		var ack [1]byte
		_, err := io.ReadFull(pipe, ack[:])
		ready <- err == nil && ack[0] == 1
	}()
	select {
	case ok := <-ready:
		if ok {
			child.Process.Release()
			serviceSwitch <- struct{}{}
			return nil
		}
	case <-time.After(10 * time.Second):
	}
	child.Process.Kill()
	child.Wait()
	return errors.New("Windows update guard did not start")
}

func runUpdateGuard() {
	if len(os.Args) < 2 || os.Args[1] != windowsGuardFlag {
		return
	}
	if len(os.Args) != 4 || !windowsServiceToken() {
		os.Exit(1)
	}
	u := windowsUpdatePaths()
	exe, err := os.Executable()
	pid, parseErr := strconv.ParseUint(os.Args[2], 10, 32)
	if err != nil || parseErr != nil || !strings.EqualFold(exe, u.previous) || u.loadWindowsRecord() != nil ||
		u.record.Phase != "trial" || u.record.Target.Attempt != os.Args[3] || !matchesWindowsBinary(u.previous, u.record.OldDigest) {
		os.Exit(1)
	}
	if !u.guardWindowsService(uint32(pid)) {
		os.Exit(1)
	}
	os.Exit(0)
}

func waitServiceStopped(service *mgr.Service) bool {
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		state, err := service.Query()
		if err != nil {
			return false
		}
		if state.State == svc.Stopped {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (u *serviceUpdater) guardWindowsService(pid uint32) bool {
	service, err := updateService()
	if err != nil {
		return false
	}
	defer service.Close()
	parent, err := windowsProcess(pid, u.live, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(parent)
	status, err := service.Query()
	if err != nil || status.ProcessId != pid {
		return false
	}
	if _, err = os.Stdout.Write([]byte{1}); err != nil {
		return false
	}
	if wait, err := windows.WaitForSingleObject(parent, 45000); err != nil || wait != windows.WAIT_OBJECT_0 || !waitServiceStopped(service) {
		return false
	}

	target := u.record.Target
	if !u.stopRequested() && matchesWindowsBinary(u.live, u.record.OldDigest) && matchesWindowsBinary(u.candidate, target.BinarySha256) &&
		replaceIdentityFile(u.candidate, u.live) == nil && service.Start("trial", target.Attempt, strconv.Itoa(os.Getpid())) == nil {
		if u.watchWindowsTrial(service) {
			return true
		}
	}
	// Never infer a rollback from a timeout or a lost receipt. Re-read the
	// durable decision only after confirming the trial process has gone away.
	if !waitServiceStopped(service) || u.loadWindowsRecord() != nil || u.record.Target.Attempt != target.Attempt || u.record.Phase != "trial" {
		return false
	}
	if !matchesWindowsBinary(u.live, u.record.OldDigest) {
		if !matchesWindowsBinary(u.live, target.BinarySha256) || copyWindowsImage(u.previous, u.live, u.record.OldDigest) != nil {
			return false
		}
	}
	if u.stopRequested() {
		return true
	}
	return service.Start() == nil
}

func (u *serviceUpdater) watchWindowsTrial(service *mgr.Service) bool {
	deadline := time.Now().Add(120 * time.Second)
	for {
		if _, err := os.Lstat(u.journal); os.IsNotExist(err) {
			return true
		}
		if u.loadWindowsRecord() == nil && u.record.Phase == "committed" {
			return true
		}
		state, err := service.Query()
		if err != nil || state.State == svc.Stopped {
			return false
		}
		if time.Now().After(deadline) {
			if state.State == svc.Running && state.ProcessId != 0 {
				h, err := windowsProcess(state.ProcessId, u.live, windows.PROCESS_TERMINATE)
				if err == nil {
					defer windows.CloseHandle(h)
					if u.loadWindowsRecord() == nil && u.record.Phase == "trial" {
						windows.TerminateProcess(h, 1)
						windows.WaitForSingleObject(h, 5000)
					}
				}
			}
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}
