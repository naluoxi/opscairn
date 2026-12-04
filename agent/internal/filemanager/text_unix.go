//go:build linux || darwin

package filemanager

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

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
	if before.Mode&unix.S_IFMT != unix.S_IFREG {
		return filemanagement.Response{}, errInvalid
	}
	if before.Size > filemanagement.MaxTextBytes {
		return filemanagement.Response{}, errText
	}
	content, err := io.ReadAll(io.LimitReader(file, filemanagement.MaxTextBytes+1))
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

func (d *directory) saveText(ctx context.Context, request filemanagement.Request) (filemanagement.Response, error) {
	if !filemanagement.ValidText([]byte(request.Content)) {
		return filemanagement.Response{}, errText
	}
	original, stat, err := d.open(unix.O_RDONLY)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer original.Close()
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return filemanagement.Response{}, errMetadata
	}
	if err := plainMetadata(int(original.Fd())); err != nil {
		return filemanagement.Response{}, err
	}
	current, err := d.readText()
	if err != nil {
		return filemanagement.Response{}, err
	}
	if request.Version == "" || request.Version != current.Version || !d.linked(stat) {
		return filemanagement.Response{}, errChanged
	}
	if bytes.Equal([]byte(current.Content), []byte(request.Content)) {
		return current, nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return filemanagement.Response{}, err
	}
	name := ".opscairn-edit-" + hex.EncodeToString(nonce[:])
	fd, err := unix.Openat(int(d.file.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return filemanagement.Response{}, err
	}
	staged := os.NewFile(uintptr(fd), name)
	defer staged.Close()
	defer unix.Unlinkat(int(d.file.Fd()), name, 0)
	if _, err := io.WriteString(staged, request.Content); err != nil {
		return filemanagement.Response{}, err
	}
	if err := restoreMetadata(staged, stat); err != nil {
		return filemanagement.Response{}, err
	}
	if err := checkStagedTextMetadata(int(original.Fd()), fd); err != nil {
		return filemanagement.Response{}, err
	}
	if err := staged.Sync(); err != nil {
		return filemanagement.Response{}, err
	}
	var written unix.Stat_t
	if err := unix.Fstat(fd, &written); err != nil {
		return filemanagement.Response{}, err
	}
	before, err := d.readText()
	if err != nil {
		return filemanagement.Response{}, err
	}
	if request.Version != before.Version || !d.linked(stat) {
		return filemanagement.Response{}, errChanged
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	// Atomic publication follows the final check. External writers do not take
	// our per-path lock; there is a TOCTOU window, not an atomic content CAS.
	if err := unix.Renameat(int(d.file.Fd()), name, int(d.file.Fd()), d.name); err != nil {
		return filemanagement.Response{}, err
	}
	if err := d.file.Sync(); err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	var after unix.Stat_t
	if err := unix.Fstatat(int(d.file.Fd()), d.name, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	if after.Dev != written.Dev || after.Ino != written.Ino || after.Uid != stat.Uid || after.Gid != stat.Gid || after.Mode&07777 != stat.Mode&07777 {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	result, err := d.readText()
	if err != nil || result.Content != request.Content || result.Version != d.view(after, []byte(result.Content), true).Version {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	return result, nil
}

// Data must be complete before restoring ownership and execution/special bits.
func restoreMetadata(staged *os.File, stat unix.Stat_t) error {
	fd := int(staged.Fd())
	if err := unix.Fchown(fd, int(stat.Uid), int(stat.Gid)); err != nil {
		return err
	}
	if err := unix.Fchmod(fd, uint32(stat.Mode&0o7777)); err != nil {
		return err
	}
	// chmod may succeed while the kernel clears unsupported permission bits.
	// Verify the actual staged inode before publishing, rather than trusting the
	// syscall's return value or reporting a changed mode as a successful save.
	var stagedStat unix.Stat_t
	if err := unix.Fstat(fd, &stagedStat); err != nil {
		return err
	}
	if stagedStat.Mode&0o7777 != stat.Mode&0o7777 || stagedStat.Uid != stat.Uid || stagedStat.Gid != stat.Gid {
		return errMetadata
	}
	if err := plainMetadata(fd); err != nil {
		return err
	}
	return nil
}
