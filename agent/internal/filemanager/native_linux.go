//go:build linux

package filemanager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/naluoxi/opscairn/agent/internal/filemeta"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func Supported() bool { return true }

func errorCode(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.Is(err, os.ErrExist):
		return "exists"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	case errors.Is(err, unix.EXDEV):
		return "cross_device"
	case errors.Is(err, unix.EROFS):
		return "read_only"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EOPNOTSUPP):
		return "unsupported"
	default:
		return typedError(err)
	}
}

func (m *Manager) Handle(ctx context.Context, request filemanagement.Request) (filemanagement.Response, error) {
	if request.Operation == "move" || request.Operation == "move_attributes" {
		return m.move(ctx, request)
	}
	dir, err := openDirectory(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer dir.file.Close()
	switch request.Operation {
	case "attributes", "read_text":
	case "save_text", "rename", "chmod":
		release, err := m.lock(ctx, filepath.Join(dir.path, dir.name))
		if err != nil {
			return filemanagement.Response{}, err
		}
		defer release()
	default:
		return filemanagement.Response{}, errInvalid
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	if request.Operation == "read_text" {
		return dir.readText()
	}
	if request.Operation == "save_text" {
		return dir.saveText(ctx, request)
	}
	file, stat, err := dir.open(unix.O_PATH)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer file.Close()
	current := dir.view(stat, nil, false)
	if request.Operation == "attributes" {
		return current, nil
	}
	if request.Version == "" || request.Version != current.Version || !dir.linked(stat) {
		return filemanagement.Response{}, errChanged
	}
	previousPermissions := stat.Mode & 0o7777
	previousPath := current.Path
	switch request.Operation {
	case "rename":
		if !filemanagement.ValidName(request.NewName) || request.NewName == dir.name {
			return filemanagement.Response{}, errInvalid
		}
		if err := ctx.Err(); err != nil {
			return filemanagement.Response{}, err
		}
		// NOREPLACE protects destination existence atomically. It does not make the
		// source-identity comparison atomic with an arbitrary external replacement.
		if err := unix.Renameat2(int(dir.file.Fd()), dir.name, int(dir.file.Fd()), request.NewName, unix.RENAME_NOREPLACE); err != nil {
			return filemanagement.Response{}, err
		}
		dir.name = request.NewName
	case "chmod":
		if request.Permissions > 0o7777 || request.Permissions&0o7000 != stat.Mode&0o7000 {
			return filemanagement.Response{}, errInvalid
		}
		if stat.Mode&unix.S_IFMT == unix.S_IFREG && stat.Nlink != 1 {
			return filemanagement.Response{}, errMetadata
		}
		if err := ctx.Err(); err != nil {
			return filemanagement.Response{}, err
		}
		// O_PATH permits chmod of a selected owner's unreadable file. The procfs
		// descriptor is stable; this never follows a mutable user-supplied symlink.
		descriptor := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
		var selected unix.Stat_t
		if err := unix.Stat(descriptor, &selected); err != nil {
			return filemanagement.Response{}, errUnsupported
		}
		if selected.Dev != stat.Dev || selected.Ino != stat.Ino {
			return filemanagement.Response{}, errChanged
		}
		if err := unix.Chmod(descriptor, request.Permissions); err != nil {
			return filemanagement.Response{}, err
		}
		if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
			return filemanagement.Response{}, err
		}
		if stat.Mode&0o7777 != request.Permissions {
			return filemanagement.Response{}, operationError("unconfirmed")
		}
	}
	var after unix.Stat_t
	if err := unix.Fstatat(int(dir.file.Fd()), dir.name, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	if after.Dev != stat.Dev || after.Ino != stat.Ino || request.Operation == "chmod" && after.Mode&0o7777 != request.Permissions {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	result := dir.view(after, nil, false)
	if request.Operation == "chmod" {
		result.PreviousPermissions = &previousPermissions
	}
	if request.Operation == "rename" {
		result.PreviousPath = previousPath
	}
	return result, nil
}

func plainMetadata(fd int) error {
	extended, err := filemeta.HasExtended(fd)
	if err != nil {
		return err
	}
	if extended {
		return errMetadata
	}
	return nil
}

func checkStagedTextMetadata(int, int) error { return nil }
