//go:build linux || darwin

package filemanager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/naluoxi/opscairn/agent/internal/textwrite"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

type directory struct {
	file *os.File
	path string
	name string
	stat unix.Stat_t
}

func openDirectory(filename string) (*directory, error) {
	if len(filename) > 4096 || !filepath.IsAbs(filename) || strings.ContainsRune(filename, 0) || !filemanagement.ValidName(filepath.Base(filename)) {
		return nil, errInvalid
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(filename))
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	result := &directory{file: os.NewFile(uintptr(fd), parent), path: parent, name: filepath.Base(filename)}
	if err := unix.Fstat(fd, &result.stat); err != nil {
		result.file.Close()
		return nil, err
	}
	return result, nil
}

func (d *directory) currentParent() bool {
	var actual unix.Stat_t
	return unix.Stat(d.path, &actual) == nil && actual.Dev == d.stat.Dev && actual.Ino == d.stat.Ino
}

func (d *directory) open(flags int) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	fd, err := unix.Openat(int(d.file.Fd()), d.name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, stat, errInvalid
		}
		return nil, stat, err
	}
	file := os.NewFile(uintptr(fd), d.name)
	if err := unix.Fstat(fd, &stat); err != nil {
		file.Close()
		return nil, stat, err
	}
	kind := stat.Mode & unix.S_IFMT
	if kind != unix.S_IFREG && kind != unix.S_IFDIR {
		file.Close()
		return nil, stat, errInvalid
	}
	return file, stat, nil
}

type identity struct {
	Path                                     string
	ParentDevice, ParentInode                uint64
	Device, Inode                            uint64
	Mode, UID, GID                           uint32
	Links                                    uint64
	Size                                     int64
	Modified, ModifiedNS, Changed, ChangedNS int64
}

func (d *directory) view(stat unix.Stat_t, content []byte, text bool) filemanagement.Response {
	facts := identity{Path: filepath.Join(d.path, d.name), ParentDevice: uint64(d.stat.Dev), ParentInode: d.stat.Ino, Device: uint64(stat.Dev), Inode: stat.Ino, Mode: uint32(stat.Mode), UID: stat.Uid, GID: stat.Gid, Links: uint64(stat.Nlink), Size: stat.Size, Modified: int64(stat.Mtim.Sec), ModifiedNS: int64(stat.Mtim.Nsec), Changed: int64(stat.Ctim.Sec), ChangedNS: int64(stat.Ctim.Nsec)}
	encoded, _ := json.Marshal(facts)
	digest := sha256.New()
	_, _ = digest.Write(encoded)
	prefix := "meta-v1:"
	if text {
		prefix = "text-v1:"
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write(content)
	}
	return filemanagement.Response{Path: facts.Path, Version: prefix + hex.EncodeToString(digest.Sum(nil)), Content: string(content), Size: stat.Size, Permissions: uint32(stat.Mode & 0o7777), Directory: stat.Mode&unix.S_IFMT == unix.S_IFDIR}
}

func (d *directory) linked(stat unix.Stat_t) bool {
	var actual unix.Stat_t
	return d.currentParent() && unix.Fstatat(int(d.file.Fd()), d.name, &actual, unix.AT_SYMLINK_NOFOLLOW) == nil && actual.Dev == stat.Dev && actual.Ino == stat.Ino && actual.Mode == stat.Mode && actual.Uid == stat.Uid && actual.Gid == stat.Gid && actual.Size == stat.Size && actual.Mtim == stat.Mtim && actual.Ctim == stat.Ctim && actual.Nlink == stat.Nlink
}

func (d *directory) readText() (filemanagement.Response, error) {
	file, before, err := d.open(unix.O_RDONLY)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer file.Close()
	unlock := textwrite.Lock(uint64(before.Dev), uint64(before.Ino))
	defer unlock()
	if err := unix.Fstat(int(file.Fd()), &before); err != nil {
		return filemanagement.Response{}, err
	}
	return d.readTextFrom(file, before)
}

func (d *directory) readTextFrom(file *os.File, before unix.Stat_t) (filemanagement.Response, error) {
	if before.Mode&unix.S_IFMT != unix.S_IFREG {
		return filemanagement.Response{}, errInvalid
	}
	if before.Size > filemanagement.MaxTextBytes {
		return filemanagement.Response{}, errText
	}
	content, err := io.ReadAll(io.NewSectionReader(file, 0, filemanagement.MaxTextBytes+1))
	if err != nil {
		return filemanagement.Response{}, err
	}
	if !filemanagement.ValidText(content) {
		return filemanagement.Response{}, errText
	}
	if !d.linked(before) || int64(len(content)) != before.Size {
		return filemanagement.Response{}, errChanged
	}
	return d.view(before, content, true), nil
}

func (d *directory) saveText(ctx context.Context, request filemanagement.Request) (result filemanagement.Response, err error) {
	if !filemanagement.ValidText([]byte(request.Content)) {
		return filemanagement.Response{}, errText
	}
	// Defer opening for writing until after version validation. A writable
	// open alone can trigger an OverlayFS copy-up even for no-op requests.
	original, before, err := d.open(unix.O_RDONLY)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer original.Close()
	if before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 {
		return filemanagement.Response{}, errMetadata
	}
	unlock := textwrite.Lock(uint64(before.Dev), uint64(before.Ino))
	defer unlock()
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	current, err := d.readTextFrom(original, before)
	if err != nil {
		return filemanagement.Response{}, err
	}
	if request.Version == "" || request.Version != current.Version {
		return filemanagement.Response{}, errChanged
	}
	if request.Content == current.Content {
		return current, nil
	}
	file, opened, err := d.open(unix.O_RDWR)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			result, err = filemanagement.Response{}, operationError("unconfirmed")
		}
	}()
	// Copy-up can advance timestamps on a writable open. Require the same
	// inode, permissions, size and bytes, and check the new path binding.
	if opened.Dev != before.Dev || opened.Ino != before.Ino || opened.Nlink != 1 ||
		opened.Mode != before.Mode || opened.Uid != before.Uid || opened.Gid != before.Gid ||
		opened.Size != before.Size || !d.linked(opened) {
		return filemanagement.Response{}, errChanged
	}
	if err := textwrite.Rewrite(ctx, file, current.Content, request.Content); err != nil {
		return filemanagement.Response{}, textSaveError(err)
	}
	var after unix.Stat_t
	if unix.Fstat(int(file.Fd()), &after) != nil || after.Mode != before.Mode || after.Uid != before.Uid || after.Gid != before.Gid || after.Nlink != 1 {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	result, err = d.readTextFrom(file, after)
	if err != nil || result.Content != request.Content {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	return result, nil
}
