//go:build linux || darwin

package aifile

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/naluoxi/opscairn/proto/execution"
	"golang.org/x/sys/unix"
)

// Serialize this process's edits through the final baseline check and rename.
// This is not a sandbox against an unrelated process with equal privileges.
var editMu sync.Mutex

type directory struct {
	file     *os.File
	path     string
	identity string
}

func openParent(filename string) (*directory, error) {
	if err := validatePath(filename); err != nil {
		return nil, err
	}
	physical, err := filepath.EvalSymlinks(filepath.Dir(filename))
	if err != nil {
		return nil, failure("file_parent_unavailable")
	}
	if protectedPath(filepath.Join(physical, filepath.Base(filename))) {
		return nil, failure("protected_path")
	}
	fd, err := openDirectory(physical)
	if err != nil {
		return nil, failure("file_parent_unavailable")
	}
	file := os.NewFile(uintptr(fd), physical)
	info, err := file.Stat()
	if err != nil || !info.IsDir() {
		file.Close()
		return nil, failure("file_parent_unavailable")
	}
	return &directory{file: file, path: physical, identity: directoryIdentity(info)}, nil
}

func directoryIdentity(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%o:%d:%d", stat.Dev, stat.Ino, stat.Mode, stat.Uid, stat.Gid)
}

func fileIdentity(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%s:%d:%d:%d", directoryIdentity(info), stat.Nlink, info.Size(), info.ModTime().UnixNano())
}

func (d *directory) unchanged(filename string) error {
	physical, err := filepath.EvalSymlinks(filepath.Dir(filename))
	if err != nil || physical != d.path {
		return failure("file_snapshot_changed")
	}
	fd, err := openDirectory(physical)
	if err != nil {
		return failure("file_snapshot_changed")
	}
	current := os.NewFile(uintptr(fd), physical)
	defer current.Close()
	info, err := current.Stat()
	if err != nil || directoryIdentity(info) != d.identity {
		return failure("file_snapshot_changed")
	}
	return nil
}

// Resolve every directory component through a held descriptor. O_NOFOLLOW on
// only the last component would still permit a replaced ancestor symlink.
func openDirectory(physical string) (int, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, component := range strings.Split(strings.TrimPrefix(physical, "/"), "/") {
		if component == "" {
			continue
		}
		next, err := unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

func (d *directory) snapshot(filename string) (*execution.FileSnapshot, error) {
	leaf := filepath.Base(filename)
	snapshot := &execution.FileSnapshot{
		Path: filename, ParentPath: d.path, ParentIdentity: d.identity,
		Mode: 0644, UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()),
	}
	fd, err := unix.Openat(int(d.file.Fd()), leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		if err := d.unchanged(filename); err != nil {
			return nil, err
		}
		snapshot.Hash = contentHash("")
		return snapshot, nil
	}
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, failure("file_link_unsupported")
		}
		return nil, failure("file_access_failed")
	}
	file := os.NewFile(uintptr(fd), filename)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, failure("file_type_unsupported")
	}
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Nlink != 1 {
		return nil, failure("file_link_unsupported")
	}
	if info.Size() > execution.MaxFileBytes {
		return nil, failure("file_size_limit")
	}
	content, err := io.ReadAll(io.LimitReader(file, execution.MaxFileBytes+1))
	if err != nil {
		return nil, failure("file_access_failed")
	}
	if err := validateContent(string(content)); err != nil {
		clear(content)
		return nil, err
	}
	current, err := file.Stat()
	if err != nil || fileIdentity(info) != fileIdentity(current) || int64(len(content)) != info.Size() {
		clear(content)
		return nil, failure("file_snapshot_changed")
	}
	var linked unix.Stat_t
	if err := unix.Fstatat(int(d.file.Fd()), leaf, &linked, unix.AT_SYMLINK_NOFOLLOW); err != nil || linked.Dev != stat.Dev || linked.Ino != stat.Ino || linked.Nlink != 1 {
		clear(content)
		return nil, failure("file_snapshot_changed")
	}
	if err := d.unchanged(filename); err != nil {
		clear(content)
		return nil, err
	}
	snapshot.Identity, snapshot.Exists = fileIdentity(info), true
	snapshot.Mode, snapshot.UID, snapshot.GID = uint32(stat.Mode)&07777, stat.Uid, stat.Gid
	snapshot.Size, snapshot.Content = info.Size(), string(content)
	snapshot.Hash = contentHash(snapshot.Content)
	clear(content)
	return snapshot, nil
}

func contentHash(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

// Read obtains bounded text and immutable consumption facts from the same open
// file descriptor. A missing leaf is a creation snapshot, never an empty read.
func Read(filename string) (*execution.FileSnapshot, error) {
	directory, err := openParent(filename)
	if err != nil {
		return nil, err
	}
	defer directory.file.Close()
	return directory.snapshot(filename)
}

func sameSnapshot(expected, actual *execution.FileSnapshot) bool {
	return expected != nil && actual != nil && *expected == *actual
}

func (d *directory) editMetadata(filename, identity string) error {
	fd, err := unix.Openat(int(d.file.Fd()), filepath.Base(filename), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return failure("file_snapshot_changed")
	}
	file := os.NewFile(uintptr(fd), filename)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || fileIdentity(info) != identity {
		return failure("file_snapshot_changed")
	}
	return supportedEditMetadata(fd)
}

// EditContext consumes one prior snapshot and replaces the leaf atomically.
// Cancellation observed before publication stops replacement. After publication,
// cleanup and verification finish independently and report completed or unknown.
func EditContext(ctx context.Context, request execution.FileRequest) (*execution.FileSnapshot, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if request.Expected == nil || request.Path != request.Expected.Path {
		return nil, failure("file_snapshot_required")
	}
	if err := validateContent(request.Content); err != nil {
		return nil, err
	}
	editMu.Lock()
	defer editMu.Unlock()
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	directory, err := openParent(request.Path)
	if err != nil {
		return nil, err
	}
	defer directory.file.Close()
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	current, err := directory.snapshot(request.Path)
	if err != nil {
		return nil, err
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if !sameSnapshot(request.Expected, current) {
		return nil, failure("file_snapshot_changed")
	}
	if current.Exists {
		if err := directory.editMetadata(request.Path, current.Identity); err != nil {
			return nil, err
		}
	}
	if current.Exists && current.Content == request.Content {
		return current, nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, failure("file_write_failed")
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	temporary := ".opscairn-edit-" + hex.EncodeToString(nonce[:])
	fd, err := unix.Openat(int(directory.file.Fd()), temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, failure("file_write_failed")
	}
	file := os.NewFile(uintptr(fd), temporary)
	defer file.Close()
	defer unix.Unlinkat(int(directory.file.Fd()), temporary, 0)
	// Check inheritance before writing data or changing a mode that can clear ACLs.
	if err := supportedStagedMetadata(fd); err != nil {
		return nil, err
	}
	if err := unix.Fchown(fd, int(current.UID), int(current.GID)); err != nil {
		return nil, failure("file_write_failed")
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if n, err := io.WriteString(file, request.Content); err != nil || n != len(request.Content) {
		return nil, failure("file_write_failed")
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if err := unix.Fchmod(fd, current.Mode); err != nil {
		return nil, failure("file_write_failed")
	}
	if err := file.Sync(); err != nil {
		return nil, failure("file_write_failed")
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if err := supportedStagedMetadata(fd); err != nil {
		return nil, err
	}
	before, err := directory.snapshot(request.Path)
	if err != nil {
		return nil, err
	}
	if !sameSnapshot(request.Expected, before) {
		return nil, failure("file_snapshot_changed")
	}
	if current.Exists {
		if err := directory.editMetadata(request.Path, current.Identity); err != nil {
			return nil, err
		}
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	var staged, opened unix.Stat_t
	if unix.Fstatat(int(directory.file.Fd()), temporary, &staged, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		unix.Fstat(fd, &opened) != nil || staged.Dev != opened.Dev || staged.Ino != opened.Ino ||
		staged.Nlink != 1 || staged.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, failure("file_snapshot_changed")
	}
	leaf := filepath.Base(request.Path)
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if current.Exists {
		err = unix.Renameat(int(directory.file.Fd()), temporary, int(directory.file.Fd()), leaf)
	} else {
		// Linking an exclusive temporary inode publishes a new leaf without
		// replacing a file that appeared after the absence check.
		err = unix.Linkat(int(directory.file.Fd()), temporary, int(directory.file.Fd()), leaf, 0)
	}
	if err != nil {
		if errors.Is(err, unix.EEXIST) {
			return nil, failure("file_snapshot_changed")
		}
		return nil, failure("file_write_failed")
	}
	if !current.Exists {
		if err := unix.Unlinkat(int(directory.file.Fd()), temporary, 0); err != nil {
			return nil, failure("file_outcome_unknown")
		}
	}
	if err := directory.file.Sync(); err != nil {
		return nil, failure("file_outcome_unknown")
	}
	result, err := directory.snapshot(request.Path)
	if err != nil || result.Content != request.Content {
		return nil, failure("file_outcome_unknown")
	}
	return result, nil
}
