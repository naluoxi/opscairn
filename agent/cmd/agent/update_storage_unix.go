//go:build linux || darwin

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func updateSpace(dir string, size uint64) bool {
	var fs unix.Statfs_t
	return unix.Statfs(dir, &fs) == nil && uint64(fs.Bavail)*uint64(fs.Bsize) >= size
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
