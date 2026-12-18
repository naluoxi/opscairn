package smartcollector

import (
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

func trustedSmartctl(binary string) bool {
	return trustedExecutable(os.DirFS("/"), binary, 0)
}

// DSM may link /opt to a volume. Check each directory and link before
// following it, including the target's parents. An untrusted link can
// redirect even --version to an unrelated, root-owned executable.
func trustedExecutable(root fs.FS, binary string, uid uint32) bool {
	if !path.IsAbs(binary) {
		return false
	}
	dir, links := ".", 0
	parts := strings.Split(binary, "/")
	for len(parts) != 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			dir = path.Dir(dir)
			continue
		}
		name := path.Join(dir, part)
		info, err := fs.Lstat(root, name)
		if err != nil {
			return false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uid {
			return false
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			links++
			if links > 40 {
				return false
			}
			target, err := fs.ReadLink(root, name)
			if err != nil {
				return false
			}
			if path.IsAbs(target) {
				dir = "."
			}
			parts = append(strings.Split(target, "/"), parts...)
			continue
		}
		if info.Mode().Perm()&0022 != 0 {
			return false
		}
		if len(parts) == 0 {
			return info.Mode().IsRegular() && info.Mode().Perm()&0100 != 0
		}
		if !info.IsDir() {
			return false
		}
		dir = name
	}
	return false
}
