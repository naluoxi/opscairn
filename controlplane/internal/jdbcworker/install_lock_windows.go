package jdbcworker

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func tryInstallLock(file *os.File) (func(), error) {
	position := &windows.Overlapped{}
	handle := windows.Handle(file.Fd())
	err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, position)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = windows.UnlockFileEx(handle, 0, 1, 0, position) }, nil
}
