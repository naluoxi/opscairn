//go:build linux

package filemanager

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func TestNativeUploadStagesAndPreservesMetadata(t *testing.T) {
	manager := New()
	root := t.TempDir()
	filename := filepath.Join(root, "binary")
	data := []byte{0, 255, 1, 2, 3, 0}
	result, err := manager.upload(context.Background(), filemanagement.Request{Operation: "upload", Path: filename, Size: int64(len(data))}, bytes.NewReader(append(append([]byte{}, data...), filemanagement.UploadComplete)), func() error {
		if _, err := os.Stat(filename); !os.IsNotExist(err) {
			t.Fatal("new target published before body")
		}
		return nil
	})
	if err != nil || result.Permissions != 0600 || result.Size != int64(len(data)) {
		t.Fatal("new upload", err)
	}
	for _, mode := range []uint32{04755, 02755, 01755, 07755} {
		if err := unix.Chmod(filename, mode); err != nil {
			t.Fatal(err)
		}
		var original unix.Stat_t
		if err := unix.Stat(filename, &original); err != nil {
			t.Fatal(err)
		}
		attrs, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "attributes", Path: filename})
		if err != nil {
			t.Fatal(err)
		}
		request := filemanagement.Request{Operation: "upload", Path: filename, Size: 3, Overwrite: true, Version: attrs.Version}
		result, err = manager.upload(context.Background(), request, bytes.NewReader([]byte{'n', 'e', 'w', filemanagement.UploadComplete}), func() error { return nil })
		if err != nil || result.Permissions != mode {
			t.Fatal("special mode lost", mode, err)
		}
		var actual unix.Stat_t
		if err := unix.Stat(filename, &actual); err != nil || actual.Uid != original.Uid || actual.Gid != original.Gid || actual.Mode&07777 != mode {
			t.Fatal("owner/group/mode changed", err)
		}
	}
	original, _ := os.ReadFile(filename)
	_, err = manager.upload(context.Background(), filemanagement.Request{Operation: "upload", Path: filename, Size: 50, Overwrite: true}, bytes.NewReader([]byte("short")), func() error { return nil })
	if err == nil {
		t.Fatal("short upload succeeded")
	}
	after, _ := os.ReadFile(filename)
	if !bytes.Equal(after, original) {
		t.Fatal("interrupted upload damaged original")
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Fatal("temporary files leaked")
	}
}

func TestNativeUploadRejectsConflictsAndIncompleteCommit(t *testing.T) {
	manager := New()
	root := t.TempDir()
	filename := filepath.Join(root, "target")
	os.WriteFile(filename, []byte("original"), 0600)
	for _, failure := range []string{"existing", "changed", "missing_marker", "new_race"} {
		t.Run(failure, func(t *testing.T) {
			target := filename
			request := filemanagement.Request{Operation: "upload", Path: target, Size: 3, Overwrite: true}
			if failure == "new_race" {
				request.Path = filepath.Join(root, "new")
				request.Overwrite = false
			}
			if failure == "existing" {
				request.Overwrite = false
			}
			source := []byte{'n', 'e', 'w', filemanagement.UploadComplete}
			if failure == "missing_marker" {
				source = source[:3]
			}
			_, err := manager.upload(context.Background(), request, bytes.NewReader(source), func() error {
				switch failure {
				case "existing":
					t.Fatal("body accepted before existence rejection")
				case "changed":
					if err := os.WriteFile(target, []byte("external"), 0600); err != nil {
						t.Fatal(err)
					}
				case "new_race":
					os.WriteFile(request.Path, []byte("race winner"), 0600)
				}
				return nil
			})
			if err == nil {
				t.Fatal("unsafe upload succeeded")
			}
			if failure == "existing" && !errors.Is(err, os.ErrExist) {
				t.Fatal(err)
			}
			if failure == "changed" {
				if !errors.Is(err, errChanged) {
					t.Fatal(err)
				}
				content, readErr := os.ReadFile(target)
				if readErr != nil || string(content) != "external" {
					t.Fatalf("external edit lost: %q, %v", content, readErr)
				}
				entries, readErr := os.ReadDir(root)
				if readErr != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(target) {
					t.Fatalf("unexpected files after conflict: %v, %v", entries, readErr)
				}
			}
			if failure == "new_race" {
				contents, _ := os.ReadFile(request.Path)
				if string(contents) != "race winner" {
					t.Fatal("new upload clobbered race winner")
				}
			}
		})
	}
}

func TestNativeUploadWireFraming(t *testing.T) {
	left, right := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	defer left.Close()
	go func() { defer right.Close(); New().Serve(ctx, right) }()
	_ = left.SetDeadline(time.Now().Add(3 * time.Second))
	target := filepath.Join(t.TempDir(), "wire")
	request := filemanagement.Request{Operation: "upload", Path: target, Size: 4}
	if err := json.NewEncoder(left).Encode(request); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(left)
	var response filemanagement.Response
	if err := decoder.Decode(&response); err != nil || !response.Ready {
		t.Fatal("ready handshake missing", err)
	}
	if _, err := left.Write([]byte{0, 255, '\n', 'x', filemanagement.UploadComplete}); err != nil {
		t.Fatal(err)
	}
	response = filemanagement.Response{}
	if err := decoder.Decode(&response); err != nil || response.Error != "" || response.Ready || response.Size != 4 {
		t.Fatal("streamed result", err, response.Error)
	}
	_, _ = left.Write([]byte{1})
	contents, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(contents, []byte{0, 255, '\n', 'x'}) {
		t.Fatal("binary framing changed bytes", err)
	}
	// A JSON line and binary bytes may arrive in the same network read.
	header, _ := json.Marshal(request)
	combined := append(append(header, '\n'), []byte{0, 255, '\n', 'x'}...)
	reader := bufio.NewReader(bytes.NewReader(combined))
	if _, err := readRequest(reader); err != nil {
		t.Fatal(err)
	}
	tail, _ := io.ReadAll(reader)
	if !bytes.Equal(tail, []byte{0, 255, '\n', 'x'}) {
		t.Fatal("prefetched body bytes lost")
	}
}

func TestNativeUploadRejectsUnsupportedMetadataBeforeBody(t *testing.T) {
	manager := New()
	root := t.TempDir()
	original := filepath.Join(root, "original")
	os.WriteFile(original, []byte("unchanged"), 0600)
	link := filepath.Join(root, "hardlink")
	if err := os.Link(original, link); err != nil {
		t.Fatal(err)
	}
	request := filemanagement.Request{Operation: "upload", Path: original, Size: 3, Overwrite: true}
	rejectReady := func() error { t.Fatal("unsupported object accepted body"); return nil }
	if _, err := manager.upload(context.Background(), request, bytes.NewReader(nil), rejectReady); !errors.Is(err, errMetadata) {
		t.Fatal("hardlink accepted", err)
	}
	os.Remove(link)
	if err := unix.Setxattr(original, "user.opscairn", []byte("keep"), 0); err == nil {
		if _, err := manager.upload(context.Background(), request, bytes.NewReader(nil), rejectReady); !errors.Is(err, errMetadata) {
			t.Fatal("xattr accepted", err)
		}
	}
	fifo := filepath.Join(root, "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	request.Path = fifo
	if _, err := manager.upload(context.Background(), request, bytes.NewReader(nil), rejectReady); !errors.Is(err, errInvalid) {
		t.Fatal("special file accepted", err)
	}
}
