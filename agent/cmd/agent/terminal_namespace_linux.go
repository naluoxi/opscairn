//go:build linux

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func configureTerminalNamespace(cmd *exec.Cmd) bool {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Unshareflags: unix.CLONE_NEWNS,
	}
	return true
}

func namespaceUnavailable(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) ||
		errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS)
}

func (s *terminalSession) mountNamespace() (*os.File, error) {
	s.namespaceMu.Lock()
	defer s.namespaceMu.Unlock()
	if s.namespace == nil {
		return nil, nil
	}
	fd, err := unix.FcntlInt(s.namespace.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "terminal-mount-namespace"), nil
}
