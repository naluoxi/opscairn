package runtime

import (
	"context"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
)

// A single OpenSandbox execution only sees one bounded block. execd
// captures foreground output in tmpfs, so neither direction stages an
// entire large attachment in the container's root filesystem.
type transferBlock struct {
	Offset   int64  `json:"offset"`
	Transfer string `json:"transfer,omitempty"`
	Version  string `json:"version,omitempty"`
	Abort    bool   `json:"abort,omitempty"`
	data     []byte
	size     int64
}

func (b *box) execute(ctx context.Context, r workspace.Request, emit func(workspace.Output)) (workspace.Result, error) {
	if r.Import == nil && r.Export == nil {
		return b.runBlock(ctx, r, emit, nil)
	}
	return transfer(ctx, r, func(ctx context.Context, block *transferBlock) (workspace.Result, error) {
		return b.runBlock(ctx, r, nil, block)
	})
}

func transfer(ctx context.Context, r workspace.Request, run func(context.Context, *transferBlock) (workspace.Result, error)) (workspace.Result, error) {
	var block transferBlock
	if r.Import != nil {
		block.Transfer = randomID()
		defer func() {
			if block.Transfer == "" {
				return
			}
			clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			block.Abort = true
			block.data = nil
			_, _ = run(clean, &block)
		}()
	}
	for {
		if err := ctx.Err(); err != nil {
			return workspace.Result{}, err
		}
		if r.Import != nil {
			data, err := r.Import(ctx)
			if err != nil {
				return workspace.Result{}, err
			}
			if int64(len(data)) != min(workspace.TransferChunk, r.Size-block.Offset) {
				return failure("file_access", "Invalid file block"), nil
			}
			block.data = data
		}
		res, err := run(ctx, &block)
		if err != nil || res.Code != "" {
			return res, err
		}
		size := r.Size
		if r.Export != nil {
			size = block.size
			if size < 0 || size > r.Limit || int64(len(block.data)) != min(workspace.TransferChunk, size-block.Offset) {
				return failure("file_changed", "File changed during export"), nil
			}
			if err := r.Export(ctx, size, block.data); err != nil {
				return workspace.Result{}, err
			}
		}
		block.Offset += int64(len(block.data))
		block.data = nil
		if block.Offset == size {
			block.Transfer = ""
			return res, nil
		}
		if block.Version == "" {
			return failure("file_changed", "File changed during transfer"), nil
		}
	}
}
