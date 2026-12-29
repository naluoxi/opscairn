package filemanager

import (
	"context"
	"path/filepath"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func Supported() bool { return false }

func (m *Manager) Handle(ctx context.Context, request filemanagement.Request) (filemanagement.Response, error) {
	if request.Operation != "read_text" && request.Operation != "save_text" {
		return filemanagement.Response{}, errUnsupported
	}
	dir, err := openDirectory(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer dir.file.Close()
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	if request.Operation == "read_text" {
		return dir.readText()
	}
	release, err := m.lock(ctx, filepath.Join(dir.path, dir.name))
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer release()
	return dir.saveText(ctx, request)
}
