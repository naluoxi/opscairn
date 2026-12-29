//go:build linux

package filemanager

import (
	"bytes"
	"context"
	"encoding/binary"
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
		snap, err := manager.Handle(ctx, filemanagement.Request{Operation: "read_text", Path: name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Handle(ctx, filemanagement.Request{Operation: "save_text", Path: name, Version: snap.Version, Content: "x"}); err != nil {
			t.Fatal("save with xattr failed", err)
		}
		var value [4]byte
		if _, err := unix.Getxattr(name, "user.opscairn", value[:]); err != nil || string(value[:]) != "keep" {
			t.Fatalf("xattr changed: %q, %v", value, err)
		}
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

func TestNativeTextPreservesPOSIXACLAndUploadRejectsIt(t *testing.T) {
	// Linux ACL v2, with a named user so it cannot collapse to mode bits.
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct {
		tag, perm uint16
		id        uint32
	}{
		{1, 6, ^uint32(0)}, {2, 4, 12345}, {4, 0, ^uint32(0)}, {16, 4, ^uint32(0)}, {32, 0, ^uint32(0)},
	} {
		acl = binary.LittleEndian.AppendUint16(acl, entry.tag)
		acl = binary.LittleEndian.AppendUint16(acl, entry.perm)
		acl = binary.LittleEndian.AppendUint32(acl, entry.id)
	}
	for _, kind := range []string{"access", "default"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			name := filepath.Join(dir, "config.txt")
			if err := os.WriteFile(name, []byte("before"), 0600); err != nil {
				t.Fatal(err)
			}
			target := name
			if kind == "default" {
				// Only the newly staged file will inherit this ACL.
				target = dir
			}
			attr := "system.posix_acl_" + kind
			if err := unix.Setxattr(target, attr, acl, 0); err != nil {
				if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EPERM) {
					t.Skipf("POSIX ACLs unavailable: %v", err)
				}
				t.Fatal(err)
			}
			manager := New()
			read := filemanagement.Request{Operation: "read_text", Path: name}
			before, err := manager.Handle(t.Context(), read)
			if err != nil {
				t.Fatal(err)
			}
			save := filemanagement.Request{Operation: "save_text", Path: name, Version: before.Version, Content: "after"}
			saved, err := manager.Handle(t.Context(), save)
			if err != nil || saved.Content != save.Content || saved.Permissions != before.Permissions {
				t.Fatalf("save with ACL returned %+v, %v", saved, err)
			}
			upload := filemanagement.Request{Operation: "upload", Path: name, Overwrite: true, Size: 5}
			_, err = manager.upload(t.Context(), upload, bytes.NewReader(nil), func() error {
				t.Fatal("upload with ACL accepted body")
				return nil
			})
			if !errors.Is(err, errMetadata) {
				t.Fatalf("upload with ACL returned %v", err)
			}
			after, err := manager.Handle(t.Context(), read)
			if err != nil || saved.Version != after.Version || after.Content != save.Content {
				t.Fatalf("original changed after rejected upload: %+v, %v", after, err)
			}
			got := make([]byte, len(acl))
			if n, err := unix.Getxattr(target, attr, got); err != nil || !bytes.Equal(got[:n], acl) {
				t.Fatalf("ACL changed after save or rejected upload: %x, %v", got, err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Fatalf("unexpected files after save or rejected upload: %v, %v", entries, err)
			}
		})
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
