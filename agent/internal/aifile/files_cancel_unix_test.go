//go:build linux || darwin

package aifile

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
)

// Cancellation is triggered by actual staged file contents and final mode,
// rather than a call counter or a production-only test hook. The 0600 staging
// file acquires 0644 only after its complete contents have been written; the
// next context check follows its Sync and still precedes publication.
type cancelAfterStaging struct {
	context.Context
	cancel    context.CancelFunc
	directory string
	content   string
}

func (c *cancelAfterStaging) Err() error {
	if err := c.Context.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(c.directory)
	if err == nil {
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), ".opscairn-edit-") {
				continue
			}
			info, err := entry.Info()
			if err != nil || info.Mode().Perm() != 0644 {
				continue
			}
			content, err := os.ReadFile(filepath.Join(c.directory, entry.Name()))
			if err == nil && string(content) == c.content {
				c.cancel()
				break
			}
		}
	}
	return c.Context.Err()
}

func TestEditContextRejectsCancelledRequestBeforeFileAccess(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "service.cnf")
	writeFile(t, filename, "port = 3306\n", 0644)
	before := mustRead(t, filename)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := EditContext(ctx, execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
	requireCode(t, err, "file_cancelled")
	if result != nil || *mustRead(t, filename) != *before {
		t.Fatal("an already cancelled edit changed the target or returned a completed snapshot")
	}
}

func TestEditContextCancellationAfterStagingCannotPublish(t *testing.T) {
	for _, exists := range []bool{false, true} {
		name := "create"
		if exists {
			name = "replace"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			filename := filepath.Join(directory, "service.cnf")
			if exists {
				writeFile(t, filename, "port = 3306\n", 0644)
				if err := os.Chmod(filename, 0644); err != nil {
					t.Fatal(err)
				}
			}
			before := mustRead(t, filename)
			if exists {
				requirePlainEditMetadata(t, filename)
			}
			base, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &cancelAfterStaging{Context: base, cancel: cancel, directory: directory, content: "port = 3307\n"}
			result, err := EditContext(ctx, execution.FileRequest{Path: filename, Expected: before, Content: ctx.content})
			requireCode(t, err, "file_cancelled")
			if base.Err() != context.Canceled {
				t.Fatal("the test did not reach and cancel a fully staged file")
			}
			if result != nil || *mustRead(t, filename) != *before {
				t.Fatal("a cancelled staged edit was published as a new or replacement target")
			}
			entries, err := os.ReadDir(directory)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".opscairn-edit-") {
					t.Fatal("cancelled edit retained its staging file")
				}
			}
		})
	}
}
