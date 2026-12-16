package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	guardFlag      = "--internal-update-guard"
	handoffEnv     = "OPSCAIRN_UPDATE_HANDOFF"
	guardDeadline  = 120 * time.Second
	serviceRuntime = "/run/opscairn-agent"
	trialMarker    = serviceRuntime + "/trial"
	stopMarker     = serviceRuntime + "/stop-requested"
)

// The updater passes only the identity lock, installer lock and watchdog pipe
// across exec. The watchdog must not inherit either lock.
type updateHandoff struct {
	identity  int
	installer int
	pipe      int
	pid       int
}

func readHandoff() (updateHandoff, error) {
	var h updateHandoff
	raw := os.Getenv(handoffEnv)
	if raw == "" {
		return h, nil
	}
	_, err := fmt.Sscanf(raw, "%d:%d:%d:%d", &h.identity, &h.installer, &h.pipe, &h.pid)
	if err != nil || h.identity < 3 || h.installer < 3 || h.pipe < 3 || h.pid < 2 ||
		h.identity == h.installer || h.identity == h.pipe || h.installer == h.pipe {
		return h, errors.New("invalid update handoff")
	}
	for _, fd := range []int{h.identity, h.installer, h.pipe} {
		unix.CloseOnExec(fd)
	}
	return h, nil
}

func updateLock(path string, inherited int) (*os.File, error) {
	var file *os.File
	if inherited != 0 {
		file = os.NewFile(uintptr(inherited), path)
	} else {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return nil, err
		}
		file = f
	}
	expected, err := os.Lstat(path)
	actual, statErr := file.Stat()
	if err != nil || statErr != nil || !expected.Mode().IsRegular() || !os.SameFile(expected, actual) {
		file.Close()
		return nil, errors.New("invalid update lock")
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func (o *updateOptions) acquireLock() (func(), error) {
	h, err := readHandoff()
	if err != nil {
		return nil, err
	}
	o.identity, err = updateLock(o.statePath+".lock", h.identity)
	if err != nil {
		return nil, err
	}
	return func() { o.identity.Close() }, nil
}

func updateLockPath() string {
	if _, err := os.Stat("/run"); os.IsNotExist(err) {
		return "/var/run/opscairn-agent-install.lock"
	}
	return "/run/opscairn-agent-install.lock"
}

func pidfile(method string) string {
	switch method {
	case "linux-sysvinit", "linux-busybox-init":
		return serviceRuntime + "/agent.pid"
	case "linux-openrc":
		return "/run/opscairn-agent.pid"
	default:
		return ""
	}
}

func pidMatches(path string, pid int) bool {
	raw, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(raw)) == strconv.Itoa(pid)
}

func markTrial(method string) error {
	if method != "linux-sysvinit" && method != "linux-busybox-init" {
		return nil
	}
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return err
	}
	i := strings.LastIndexByte(string(stat), ')')
	fields := strings.Fields(string(stat[i+1:]))
	if i < 0 || len(fields) < 20 {
		return errors.New("invalid process stat")
	}
	return atomicIdentityFile(trialMarker, fmt.Appendf(nil, "%d %s\n", os.Getpid(), fields[19]))
}

func runUpdateGuard() {
	if len(os.Args) < 2 || os.Args[1] != guardFlag {
		return
	}
	if len(os.Args) < 5 || os.Geteuid() != 0 {
		os.Exit(1)
	}
	parent, err := strconv.Atoi(os.Args[2])
	if err != nil || parent <= 1 || os.Getppid() != parent {
		os.Exit(1)
	}
	method := os.Args[3]
	unix.CloseOnExec(3)
	read := os.NewFile(3, "parent")
	armed := os.NewFile(4, "armed")
	if _, err := armed.Write([]byte{1}); err != nil {
		os.Exit(1)
	}
	armed.Close()
	released := make(chan bool, 1)
	go func() {
		var b [1]byte
		n, _ := read.Read(b[:])
		released <- n == 1 && b[0] == 1
	}()
	deadline := time.After(guardDeadline)
	check := time.NewTicker(100 * time.Millisecond)
	defer check.Stop()
	for os.Getppid() == parent {
		select {
		case ok := <-released:
			// EOF alone is not proof of exit. Keep the timeout armed until
			// the parent is gone or has explicitly released the guard.
			if ok {
				os.Exit(0)
			}
		case <-deadline:
			// Never signal an unrelated process if the original parent has exited.
			process, err := os.FindProcess(parent)
			if err == nil && os.Getppid() == parent {
				process.Kill()
			}
			deadline = nil
		case <-check.C:
		}
	}
	path := pidfile(method)
	// systemd and procd own respawn and registration.
	if path == "" {
		os.Exit(0)
	}
	// Do not race an operator starting, stopping, upgrading or removing the
	// service. Both locks close on exec before the replacement Agent starts.
	installer, err := updateLock(updateLockPath(), 0)
	if err != nil {
		os.Exit(0)
	}
	defer installer.Close()
	if method != "linux-openrc" {
		service, err := updateLock(filepath.Join(serviceRuntime, "service.lock"), 0)
		if err != nil {
			os.Exit(0)
		}
		defer service.Close()
	}
	if !pidMatches(path, parent) {
		os.Exit(0)
	}
	if _, err := os.Lstat(stopMarker); !os.IsNotExist(err) {
		os.Exit(0)
	}
	// Only recover the installed sibling. The executable may have been
	// renamed if the trial failed after committing its directory entry.
	exe, err := os.Executable()
	if err != nil {
		os.Exit(1)
	}
	live := filepath.Join(filepath.Dir(exe), "opscairn-agent")
	if filepath.Dir(filepath.Dir(live)) != "/usr/local/lib/opscairn-agent" {
		os.Exit(1)
	}
	if err := atomicIdentityFile(path, fmt.Appendf(nil, "%d\n", os.Getpid())); err != nil {
		os.Exit(1)
	}
	if _, err := os.Lstat(stopMarker); !os.IsNotExist(err) || !pidMatches(path, os.Getpid()) {
		os.Exit(0)
	}
	unix.Exec(live, append([]string{live}, os.Args[4:]...), os.Environ())
	os.Exit(1)
}

func (u *linuxUpdater) armGuard() error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	ready, signal, err := os.Pipe()
	if err != nil {
		writer.Close()
		return err
	}
	defer ready.Close()
	defer signal.Close()
	args := append([]string{guardFlag, strconv.Itoa(os.Getpid()), installMethod}, os.Args[1:]...)
	cmd := exec.Command(u.live, args...)
	cmd.ExtraFiles = []*os.File{reader, signal}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err = cmd.Start(); err != nil {
		writer.Close()
		return err
	}
	signal.Close()
	ready.SetReadDeadline(time.Now().Add(5 * time.Second))
	var ack [1]byte
	if _, err = ready.Read(ack[:]); err != nil || ack[0] != 1 {
		cmd.Process.Kill()
		cmd.Wait()
		writer.Close()
		return errors.New("watchdog startup failed")
	}
	u.guardPID = cmd.Process.Pid
	u.guard = writer
	cmd.Process.Release()
	return nil
}

func (u *linuxUpdater) releaseGuard() {
	if u.guard == nil {
		return
	}
	u.guard.Write([]byte{1})
	u.guard.Close()
	u.guard = nil
	// A stalled guard must not block reporting a completed rename. Reap
	// only our own child and stop it if it fails to consume the release byte.
	var status unix.WaitStatus
	deadline := time.Now().Add(2 * time.Second)
	for {
		child, err := unix.Wait4(u.guardPID, &status, unix.WNOHANG, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil || child != 0 {
			return
		}
		if time.Now().After(deadline) {
			_ = unix.Kill(u.guardPID, unix.SIGKILL)
			go func(pid int) {
				for {
					if _, err := unix.Wait4(pid, nil, 0, nil); err != unix.EINTR {
						return
					}
				}
			}(u.guardPID)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (u *linuxUpdater) switchProgram() error {
	if err := markTrial(installMethod); err != nil {
		return err
	}
	if err := u.armGuard(); err != nil {
		return err
	}
	defer u.releaseGuard()
	fds := []int{int(u.options.identity.Fd()), int(u.lock.Fd()), int(u.guard.Fd())}
	env := append(os.Environ(), fmt.Sprintf("%s=%d:%d:%d:%d", handoffEnv, fds[0], fds[1], fds[2], u.guardPID))
	// No concurrent child process may inherit the three descriptors while
	// CLOEXEC is temporarily cleared for the candidate.
	syscall.ForkLock.Lock()
	defer syscall.ForkLock.Unlock()
	for _, fd := range fds {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			return err
		}
		defer unix.CloseOnExec(fd)
	}
	return unix.Exec(u.candidate, os.Args, env)
}

func guardAlive(pipe *os.File) bool {
	fds := []unix.PollFd{{Fd: int32(pipe.Fd()), Events: unix.POLLOUT}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n == 1 && fds[0].Revents == unix.POLLOUT
}
