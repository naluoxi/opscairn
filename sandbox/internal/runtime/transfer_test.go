package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/naluoxi/opscairn/proto/workspace"
)

// Exercise the production unprivileged helper without a running OpenSandbox.
// Enable the 1 GiB case only where the test volume has enough space.
func TestWorkspaceFileTransfer(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python 3 is required")
	}
	dir := t.TempDir()
	stage := filepath.Join(t.TempDir(), "request")
	run := func(r workspace.Request) (workspace.Result, error) {
		return transfer(t.Context(), r, func(ctx context.Context, b *transferBlock) (workspace.Result, error) {
			payload, _ := json.Marshal(struct {
				workspace.Request
				*transferBlock
			}{r, b})
			if err := os.WriteFile(stage, append(append(payload, '\n'), b.data...), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, python, "-I", "-S", "-c", fileProgram, stage)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			var response struct {
				Data    []byte
				Version string
				Size    int64
				Error   string
			}
			if err != nil || json.Unmarshal(bytes.ReplaceAll(out, []byte("\n"), nil), &response) != nil {
				t.Fatalf("helper error %v", err)
			}
			b.Version = response.Version
			if r.Export != nil {
				b.size, b.data = response.Size, response.Data
			}
			return workspace.Result{Code: response.Error}, nil
		})
	}
	size := int64(2*workspace.TransferChunk + 1)
	if os.Getenv("OPSCAIRN_LARGE_FILE_TEST") == "1" {
		size = workspace.MaxTransferBytes
	}
	var offset int64
	source := workspace.Request{Tool: "workspace_import", Path: "sample", Size: size, Import: func(context.Context) ([]byte, error) {
		data := bytes.Repeat([]byte{byte(offset / workspace.TransferChunk)}, int(min(workspace.TransferChunk, size-offset)))
		offset += int64(len(data))
		return data, nil
	}}
	if res, err := run(source); err != nil || res.Code != "" || offset != size {
		t.Fatalf("import failed %v %s at %d", err, res.Code, offset)
	}
	offset = 0
	target := workspace.Request{Tool: "workspace_export", Path: "sample", Limit: size, Export: func(_ context.Context, total int64, data []byte) error {
		if total != size || !bytes.Equal(data, bytes.Repeat([]byte{byte(offset / workspace.TransferChunk)}, len(data))) {
			t.Fatal("transfer mismatch")
		}
		offset += int64(len(data))
		return nil
	}}
	if res, err := run(target); err != nil || res.Code != "" || offset != size {
		t.Fatalf("export failed %v %s at %d", err, res.Code, offset)
	}
	t.Logf("verified %d bytes in both directions", size)
	target.Limit = size - 1
	if res, _ := run(target); res.Code != "file_too_large" {
		t.Fatal("accepted oversized file", res.Code)
	}
	target.Limit = size
	target.Export = func(_ context.Context, _ int64, _ []byte) error {
		return os.WriteFile(filepath.Join(dir, "sample"), []byte("new contents"), 0600)
	}
	if res, err := run(target); err != nil || res.Code != "file_changed" {
		t.Fatal("export ignored a concurrent change", err, res.Code)
	}
	first := true
	source.Import = func(context.Context) ([]byte, error) {
		if !first {
			return nil, context.Canceled
		}
		first = false
		return make([]byte, workspace.TransferChunk), nil
	}
	if _, err := run(source); !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancelled transfer", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal("orphaned import")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "sample")); err != nil || string(data) != "new contents" {
		t.Fatal("cancelled import damaged original")
	}
}
