//go:build windows || darwin

package filemanager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func TestUploadNewPublishesWithoutReplacing(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "副本.bin")
	request := filemanagement.Request{Operation: "upload", Path: filepath.ToSlash(filename), Size: 4}
	manager := New()
	ctx := context.Background()
	ready := func() error { return nil }
	if _, err := manager.upload(ctx, request, strings.NewReader("copy"), ready); err == nil {
		t.Fatal("upload without completion marker succeeded")
	}
	if items, err := os.ReadDir(root); err != nil || len(items) != 0 {
		t.Fatalf("incomplete upload left files: %v (%v)", items, err)
	}
	if _, err := manager.upload(ctx, request, strings.NewReader("copy\x00"), func() error {
		return os.WriteFile(filename, []byte("race winner"), 0600)
	}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("concurrent create: %v", err)
	}
	if contents, err := os.ReadFile(filename); err != nil || string(contents) != "race winner" {
		t.Fatalf("existing file changed: %q (%v)", contents, err)
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if result, err := manager.upload(ctx, request, strings.NewReader("copy\x00"), ready); err != nil || result.Size != 4 {
		t.Fatalf("upload returned %+v, %v", result, err)
	}
	if contents, err := os.ReadFile(filename); err != nil || string(contents) != "copy" {
		t.Fatalf("published bytes %q (%v)", contents, err)
	}
}
