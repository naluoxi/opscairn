//go:build linux

package filemanager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func TestNativeOperationsPreserveFilesAndRejectConflicts(t *testing.T) {
	manager := New()
	ctx := context.Background()
	root := t.TempDir()
	name := filepath.Join(root, "config.txt")
	content := "\xef\xbb\xbf名称=first\r\n"
	if err := os.WriteFile(name, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, 0644); err != nil {
		t.Fatal(err)
	}
	read := func() filemanagement.Response {
		t.Helper()
		result, err := manager.Handle(ctx, filemanagement.Request{Operation: "read_text", Path: name})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	initial := read()
	if initial.Content != content {
		t.Fatal("read altered BOM or CRLF")
	}
	request := filemanagement.Request{Operation: "save_text", Path: name, Version: initial.Version, Content: "\xef\xbb\xbf名称=other\r\n"}
	saved, err := manager.Handle(ctx, request)
	if err != nil || saved.Content != request.Content || saved.Permissions != 0644 {
		t.Fatal("save failed", err)
	}
	if _, err := manager.Handle(ctx, request); !errors.Is(err, errChanged) {
		t.Fatal("stale save accepted", err)
	}
	if err := os.WriteFile(name, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Handle(ctx, filemanagement.Request{Operation: "save_text", Path: name, Version: saved.Version, Content: "overwrite"}); !errors.Is(err, errChanged) {
		t.Fatal("external edit accepted", err)
	}
	attributes, err := manager.Handle(ctx, filemanagement.Request{Operation: "attributes", Path: name})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := manager.Handle(ctx, filemanagement.Request{Operation: "chmod", Path: name, Version: attributes.Version, Permissions: 0755})
	if err != nil || changed.Permissions != 0755 || changed.PreviousPermissions == nil || *changed.PreviousPermissions != 0644 {
		t.Fatal("chmod readback failed", err)
	}
	destination := filepath.Join(root, "occupied")
	if err := os.WriteFile(destination, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Handle(ctx, filemanagement.Request{Operation: "rename", Path: name, Version: changed.Version, NewName: "occupied"}); !errors.Is(err, os.ErrExist) {
		t.Fatal("rename overwrote destination", err)
	}
	if data, _ := os.ReadFile(destination); string(data) != "untouched" {
		t.Fatal("destination changed")
	}
	moved, err := manager.Handle(ctx, filemanagement.Request{Operation: "rename", Path: name, Version: changed.Version, NewName: "renamed.txt"})
	if err != nil || moved.PreviousPath != name || moved.Path != filepath.Join(root, "renamed.txt") {
		t.Fatal("rename failed", err)
	}
}

func TestNativeMetadataBoundariesAndConcurrentEdits(t *testing.T) {
	manager := New()
	ctx := context.Background()
	root := t.TempDir()
	name := filepath.Join(root, "data")
	os.WriteFile(name, []byte("baseline"), 0644)
	snapshot, err := manager.Handle(ctx, filemanagement.Request{Operation: "read_text", Path: name})
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	results := make(chan error, 2)
	for _, text := range []string{"first", "second"} {
		group.Add(1)
		go func(content string) {
			defer group.Done()
			_, err := manager.Handle(ctx, filemanagement.Request{Operation: "save_text", Path: name, Version: snapshot.Version, Content: content})
			results <- err
		}(text)
	}
	group.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, errChanged) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatal("same-baseline managed edits were not serialized", successes, conflicts)
	}
	if err := unix.Setxattr(name, "user.opscairn", []byte("keep"), 0); err == nil {
		snap, _ := manager.Handle(ctx, filemanagement.Request{Operation: "read_text", Path: name})
		if _, err := manager.Handle(ctx, filemanagement.Request{Operation: "save_text", Path: name, Version: snap.Version, Content: "x"}); !errors.Is(err, errMetadata) {
			t.Fatal("xattr discarded", err)
		}
		unix.Removexattr(name, "user.opscairn")
	}
	link := filepath.Join(root, "symlink")
	os.Symlink(name, link)
	for _, operation := range []string{"attributes", "read_text", "chmod", "rename"} {
		if _, err := manager.Handle(ctx, filemanagement.Request{Operation: operation, Path: link}); !errors.Is(err, errInvalid) {
			t.Fatal("symlink accepted", operation, err)
		}
	}
	if _, err := manager.Handle(ctx, filemanagement.Request{Operation: "save_text", Path: name, Version: snapshot.Version, Content: strings.Repeat("x", filemanagement.MaxTextBytes+1)}); !errors.Is(err, errText) {
		t.Fatal("oversized edit accepted", err)
	}
}

func TestNativeChmodRetainsExistingSpecialBits(t *testing.T) {
	manager := New()
	for _, special := range []uint32{04000, 02000, 01000, 07000} {
		t.Run(fmt.Sprintf("%04o", special), func(t *testing.T) {
			name := filepath.Join(t.TempDir(), "permissions.txt")
			if err := os.WriteFile(name, []byte("permission verification\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := unix.Chmod(name, special|0755); err != nil {
				t.Fatal(err)
			}
			before, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "attributes", Path: name})
			if err != nil || before.Permissions != special|0755 {
				t.Fatal("initial special bits missing", err)
			}
			result, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "chmod", Path: name, Version: before.Version, Permissions: special | 0750})
			if err != nil || result.Permissions != special|0750 {
				t.Fatal("special bits changed", err)
			}
			var actual unix.Stat_t
			if err := unix.Stat(name, &actual); err != nil || actual.Mode&07777 != special|0750 {
				t.Fatal("filesystem readback mismatch", err)
			}
			if _, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "chmod", Path: name, Version: result.Version, Permissions: 0750}); !errors.Is(err, errInvalid) {
				t.Fatal("special bits removed", err)
			}
		})
	}
}
