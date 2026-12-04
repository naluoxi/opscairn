//go:build windows || darwin

package filemanager

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func UploadSupported() bool { return true }

func errorCode(err error) string {
	switch {
	case errors.Is(err, os.ErrExist):
		return "exists"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	default:
		return typedError(err)
	}
}

func (m *Manager) upload(ctx context.Context, request filemanagement.Request, source io.Reader, ready func() error) (filemanagement.Response, error) {
	if request.Overwrite || request.Version != "" {
		return filemanagement.Response{}, errUnsupported
	}
	if request.Size < 0 || request.Size > filemanagement.MaxUploadBytes || request.Content != "" || request.NewName != "" || request.Permissions != 0 {
		return filemanagement.Response{}, errInvalid
	}
	destination, err := localUploadPath(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(destination))
	if err != nil {
		return filemanagement.Response{}, err
	}
	destination = filepath.Join(parent, filepath.Base(destination))
	if _, err := os.Lstat(destination); err == nil {
		return filemanagement.Response{}, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return filemanagement.Response{}, err
	}
	file, err := os.CreateTemp(parent, ".opscairn-upload-*")
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	if err := ready(); err != nil {
		return filemanagement.Response{}, err
	}
	if _, err := io.CopyN(file, source, request.Size); err != nil {
		return filemanagement.Response{}, err
	}
	var complete [1]byte
	if _, err := io.ReadFull(source, complete[:]); err != nil {
		return filemanagement.Response{}, err
	}
	if complete[0] != filemanagement.UploadComplete {
		return filemanagement.Response{}, errInvalid
	}
	if err := file.Sync(); err != nil {
		return filemanagement.Response{}, err
	}
	written, err := file.Stat()
	if err != nil || written.Size() != request.Size {
		return filemanagement.Response{}, errChanged
	}
	if err := file.Close(); err != nil {
		return filemanagement.Response{}, err
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	if err := publishNewUpload(file.Name(), destination); err != nil {
		return filemanagement.Response{}, err
	}
	info, err := os.Lstat(destination)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(written, info) || info.Size() != request.Size {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	return filemanagement.Response{Size: request.Size}, nil
}
