//go:build linux || darwin

package personalspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func secureDirectory(path string, mode os.FileMode, uid int) error {
	return directoryPath(path, mode, uid, true)
}

func directoryPath(path string, mode os.FileMode, uid int, create bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("unsafe_directory")
	}
	current := "/"
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) && create {
			if err := os.Mkdir(current, mode); err != nil {
				return err
			}
			info, err = os.Lstat(current)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe_directory")
		}
		var stat unix.Stat_t
		if err := unix.Lstat(current, &stat); err != nil {
			return errors.New("unsafe_directory")
		}
		if int(stat.Uid) != uid && stat.Uid != 0 {
			return errors.New("unsafe_directory")
		}
		// Root-owned sticky ancestors such as /tmp cannot have our owned child
		// replaced by a different user. Managed leaves must always be private.
		if info.Mode().Perm()&0022 != 0 && (i == len(parts)-1 || stat.Uid != 0 || stat.Mode&unix.S_ISVTX == 0) {
			return errors.New("unsafe_directory")
		}
		if i == len(parts)-1 && int(stat.Uid) != uid {
			return errors.New("unsafe_directory")
		}
		if i == len(parts)-1 && info.Mode().Perm()&^mode != 0 {
			return errors.New("unsafe_directory")
		}
	}
	return nil
}

func privateFile(path string, uid int, exclusive bool) (*os.File, error) {
	flags := unix.O_RDWR | unix.O_CREAT | unix.O_CLOEXEC | unix.O_NOFOLLOW
	if exclusive {
		flags |= unix.O_EXCL
	}
	fd, err := unix.Open(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || int(stat.Uid) != uid || stat.Mode&0777 != 0600 {
		file.Close()
		return nil, errors.New("unsafe_private_file")
	}
	return file, nil
}

func syncDirectory(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}
