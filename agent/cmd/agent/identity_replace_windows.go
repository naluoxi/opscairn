package main

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func replaceIdentityFile(source, destination string) error {
	from, err := identityFileWindowsPath(source)
	if err != nil {
		return err
	}
	to, err := identityFileWindowsPath(destination)
	if err != nil {
		return err
	}
	// Flush the same-directory replacement through Windows. A directory
	// handle does not support os.File.Sync on this platform.
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "replace", Old: source, New: destination, Err: err}
	}
	return nil
}

func identityFileWindowsPath(name string) (*uint16, error) {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(absolute, `\\?\`), strings.HasPrefix(absolute, `\\.\`):
	case strings.HasPrefix(absolute, `\\`):
		absolute = `\\?\UNC\` + absolute[2:]
	default:
		absolute = `\\?\` + absolute
	}
	return windows.UTF16PtrFromString(absolute)
}
