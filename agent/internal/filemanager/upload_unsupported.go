//go:build !linux && !windows && !darwin

package filemanager

import (
	"context"
	"io"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func UploadSupported() bool      { return false }
func errorCode(err error) string { return typedError(err) }

func (m *Manager) upload(context.Context, filemanagement.Request, io.Reader, func() error) (filemanagement.Response, error) {
	return filemanagement.Response{}, errUnsupported
}
