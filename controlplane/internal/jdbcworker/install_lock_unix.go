//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package jdbcworker

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func tryInstallLock(file *os.File) (func(), error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = unix.Flock(int(file.Fd()), unix.LOCK_UN) }, nil
}
