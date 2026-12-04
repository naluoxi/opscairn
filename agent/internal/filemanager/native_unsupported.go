//go:build !linux && !windows && !darwin

package filemanager

import (
	"context"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func Supported() bool { return false }
func (m *Manager) Handle(context.Context, filemanagement.Request) (filemanagement.Response, error) {
	return filemanagement.Response{}, errUnsupported
}
