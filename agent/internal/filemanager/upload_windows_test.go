package filemanager

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func TestWindowsUploadPublishesLongDrivePath(t *testing.T) {
	part := strings.Repeat("a", 96)
	directory := filepath.Join(t.TempDir(), part, part, part)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(directory, "副本.bin")
	request := filemanagement.Request{Path: "/" + filepath.ToSlash(filename), Size: 4}
	if result, err := New().upload(context.Background(), request, strings.NewReader("copy\x00"), func() error { return nil }); err != nil || result.Size != 4 {
		t.Fatalf("upload returned %+v, %v", result, err)
	}
	if contents, err := os.ReadFile(filename); err != nil || string(contents) != "copy" {
		t.Fatalf("published bytes %q (%v)", contents, err)
	}
}
