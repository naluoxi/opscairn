//go:build linux || darwin

package textwrite

import (
	"os"
	"syscall"
)

func checkMetadata(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return ErrChanged
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return ErrMetadata
	}
	return checkCapabilities(file)
}
