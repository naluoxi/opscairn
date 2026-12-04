//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !windows

package jdbcworker

import "os"

func tryInstallLock(*os.File) (func(), error) {
	return nil, ErrUnavailable
}
