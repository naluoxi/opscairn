package main

import "golang.org/x/sys/windows"

func updateSpace(dir string, size uint64) bool {
	path, err := windows.UTF16PtrFromString(dir)
	var available uint64
	return err == nil && windows.GetDiskFreeSpaceEx(path, &available, nil, nil) == nil && available >= size
}

// The journal and binary replacements use MoveFileEx with WRITE_THROUGH.
// Windows does not support flushing a directory handle with File.Sync.
func syncDirectory(string) error { return nil }
