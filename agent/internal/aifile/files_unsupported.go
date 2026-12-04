//go:build !linux && !darwin

package aifile

import (
	"context"

	"github.com/naluoxi/opscairn/proto/execution"
)

func Read(string) (*execution.FileSnapshot, error) {
	return nil, failure("file_capability_unavailable")
}

func EditContext(ctx context.Context, _ execution.FileRequest) (*execution.FileSnapshot, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	return nil, failure("file_capability_unavailable")
}
