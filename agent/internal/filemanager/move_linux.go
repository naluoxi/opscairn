//go:build linux

package filemanager

import (
	"context"
	"os"
	"path/filepath"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

// Move uses two pinned parent directories and an atomic no-replace rename.
// The final component is never followed, including dangling symlinks.
func (m *Manager) move(ctx context.Context, request filemanagement.Request) (filemanagement.Response, error) {
	source, err := openDirectory(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer source.file.Close()
	release, err := m.lock(ctx, filepath.Join(source.path, source.name))
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer release()
	fd, err := unix.Openat(int(source.file.Fd()), source.name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return filemanagement.Response{}, err
	}
	file := os.NewFile(uintptr(fd), source.name)
	defer file.Close()
	var before unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil {
		return filemanagement.Response{}, err
	}
	kind := before.Mode & unix.S_IFMT
	if kind != unix.S_IFREG && kind != unix.S_IFDIR && kind != unix.S_IFLNK {
		return filemanagement.Response{}, errInvalid
	}
	view := source.view(before, nil, false)
	if request.Operation == "move_attributes" {
		return view, nil
	}
	if request.Version == "" || request.Version != view.Version || !source.linked(before) {
		return filemanagement.Response{}, errChanged
	}
	target, err := openDirectory(request.Destination)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer target.file.Close()
	if !target.currentParent() {
		return filemanagement.Response{}, errChanged
	}
	if source.stat.Dev == target.stat.Dev && source.stat.Ino == target.stat.Ino && source.name == target.name {
		return filemanagement.Response{}, errInvalid
	}
	if kind == unix.S_IFDIR {
		if err := rejectDescendant(ctx, int(target.file.Fd()), before); err != nil {
			return filemanagement.Response{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	// As with rename, outside writers do not take our source lock. Recheck just
	// before rename and verify identity afterwards; a mismatch is unknown, not retryable.
	if !source.linked(before) || !target.currentParent() {
		return filemanagement.Response{}, errChanged
	}
	if err := unix.Renameat2(int(source.file.Fd()), source.name, int(target.file.Fd()), target.name, unix.RENAME_NOREPLACE); err != nil {
		return filemanagement.Response{}, err
	}
	var after unix.Stat_t
	if !target.currentParent() || unix.Fstatat(int(target.file.Fd()), target.name, &after, unix.AT_SYMLINK_NOFOLLOW) != nil || after.Dev != before.Dev || after.Ino != before.Ino {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	result := target.view(after, nil, false)
	result.PreviousPath = view.Path
	return result, nil
}

// Compare actual directory identities, so an alias cannot bypass the self-child guard.
func rejectDescendant(ctx context.Context, fd int, source unix.Stat_t) error {
	current, err := unix.Dup(fd)
	if err != nil {
		return err
	}
	defer func() { unix.Close(current) }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var here, parent unix.Stat_t
		if err := unix.Fstat(current, &here); err != nil {
			return err
		}
		if here.Dev == source.Dev && here.Ino == source.Ino {
			return errInvalid
		}
		next, err := unix.Openat(current, "..", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		if err := unix.Fstat(next, &parent); err != nil {
			unix.Close(next)
			return err
		}
		if here.Dev == parent.Dev && here.Ino == parent.Ino {
			unix.Close(next)
			return nil
		}
		unix.Close(current)
		current = next
	}
}
