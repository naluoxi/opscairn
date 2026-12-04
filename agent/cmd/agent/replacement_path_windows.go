package main

import (
	"errors"
	"os"
	"strings"
)

func sameRecoveryPath(a, b string) bool { return strings.EqualFold(a, b) }

// The Windows installer checks the protected installation and state ACLs.
func validateRecoveryDirectory(string) error { return nil }

func recoveryAuxiliaryFile(name string, allowEmpty bool) error {
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 1024*1024 || (!allowEmpty && info.Size() == 0) {
		return errors.New("an unsafe identity support file was found and retained")
	}
	return nil
}
