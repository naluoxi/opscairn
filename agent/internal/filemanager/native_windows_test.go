package filemanager

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/windows"
)

func TestWindowsNativeTextVersionAndMetadata(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "中文.ps1")
	original := "\ufeffWrite-Output 'before'\r\n"
	if err := os.WriteFile(filename, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	name, _ := windows.UTF16PtrFromString(filename)
	if err := windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_ARCHIVE); err != nil {
		t.Fatal(err)
	}
	path := "/" + filepath.ToSlash(filename)
	manager := New()
	read := func() filemanagement.Response {
		t.Helper()
		r, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	baseline := read()
	if baseline.Content != original || baseline.Version != read().Version {
		t.Fatal("read changed BOM/CRLF or produced an unstable version")
	}
	req := filemanagement.Request{Operation: "save_text", Path: path, Version: baseline.Version, Content: "\ufeffWrite-Output 'after'\r\n"}
	result, err := manager.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != req.Content || result.Version == baseline.Version || result.Version != read().Version {
		t.Fatal("saved content or version mismatch")
	}
	if _, err := manager.Handle(context.Background(), req); !errors.Is(err, errChanged) {
		t.Fatalf("stale version: %v", err)
	}
	if err := os.WriteFile(filename, []byte("external writer"), 0600); err != nil {
		t.Fatal(err)
	}
	req.Version = result.Version
	if _, err := manager.Handle(context.Background(), req); !errors.Is(err, errChanged) {
		t.Fatalf("external change: %v", err)
	}
	for _, operation := range []string{"attributes", "chmod", "rename"} {
		if _, err := manager.Handle(context.Background(), filemanagement.Request{Operation: operation, Path: path}); !errors.Is(err, errUnsupported) {
			t.Fatalf("text-only capability accepted %s: %v", operation, err)
		}
	}
	items, _ := os.ReadDir(root)
	if len(items) != 1 {
		t.Fatalf("staging/backup leaked: %v", items)
	}
}

func TestWindowsSaveTextUpdatesOpenFileInPlace(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "settings.txt")
	if err := os.WriteFile(filename, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	name, _ := windows.UTF16PtrFromString(filename)
	if err := windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_NORMAL); err != nil {
		t.Fatal(err)
	}
	// A reader sharing writes but not deletes must observe the new bytes.
	observer, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	manager := New()
	read := filemanagement.Request{Operation: "read_text", Path: "/" + filepath.ToSlash(filename)}
	current, err := manager.Handle(t.Context(), read)
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"longer text\r\n", "短", "", "final"} {
		save := filemanagement.Request{Operation: "save_text", Path: read.Path, Version: current.Version, Content: content}
		current, err = manager.Handle(t.Context(), save)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := observer.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if data, err := io.ReadAll(observer); err != nil || string(data) != content {
			t.Fatalf("open handle read %q, %v, want %q", data, err, content)
		}
		next, err := manager.Handle(t.Context(), read)
		if err != nil || next.Version != current.Version || next.Content != content {
			t.Fatalf("saved version did not match reopened file: %v", err)
		}
	}
}

func TestWindowsTextRejectsLinksStreamsAndInvalidContent(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "file.txt")
	if err := os.WriteFile(filename, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := New()
	path := "/" + filepath.ToSlash(filename)
	baseline, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	request := filemanagement.Request{Operation: "save_text", Path: path, Version: baseline.Version, Content: "new"}
	if err := os.Link(filename, filename+".hardlink"); err != nil {
		t.Fatal(err)
	}
	baseline, _ = manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path})
	request.Version = baseline.Version
	if _, err := manager.Handle(context.Background(), request); !errors.Is(err, errMetadata) {
		t.Fatalf("hard link: %v", err)
	}
	os.Remove(filename + ".hardlink")
	if err := os.WriteFile(filename+":extra", []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	baseline, _ = manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path})
	request.Version = baseline.Version
	if _, err := manager.Handle(context.Background(), request); !errors.Is(err, errMetadata) {
		t.Fatalf("alternate stream: %v", err)
	}
	if value, _ := os.ReadFile(filename + ":extra"); string(value) != "preserve" {
		t.Fatal("alternate stream modified")
	}
	if _, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path + ":extra"}); !errors.Is(err, errInvalid) {
		t.Fatalf("stream path: %v", err)
	}
	os.Remove(filename + ":extra")
	for _, content := range []string{"binary\x00", strings.Repeat("x", filemanagement.MaxTextBytes+1)} {
		if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path}); !errors.Is(err, errText) {
			t.Fatalf("invalid content: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.Handle(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled save: %v", err)
	}
}

func TestWindowsTextPreservesDACLAndRejectsReadOnlyOrOpenWriter(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "protected.txt")
	if err := os.WriteFile(filename, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FR;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(filename, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	manager := New()
	path := "/" + filepath.ToSlash(filename)
	before, err := readWindowsText(path, false)
	if err != nil {
		t.Fatal(err)
	}
	security := before.security.String()
	request := filemanagement.Request{Operation: "save_text", Path: path, Version: before.response.Version, Content: "after"}
	before.close()
	if _, err := manager.Handle(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	after, err := readWindowsText(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if after.security.String() != security {
		t.Fatal("owner/group/protected DACL changed")
	}
	after.close()
	name, _ := windows.UTF16PtrFromString(filename)
	if err := windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatal(err)
	}
	defer windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_NORMAL)
	current, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	request.Version = current.Version
	request.Content = "must not write"
	if _, err := manager.Handle(context.Background(), request); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("read-only file: %v", err)
	}
	if err := windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_NORMAL); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(filename, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := manager.Handle(context.Background(), request); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("save with open writer: %v", err)
	}
	if _, err := manager.Handle(context.Background(), filemanagement.Request{Operation: "read_text", Path: path}); err == nil {
		t.Fatal("read ignored an already open writer")
	}
	contents, _ := os.ReadFile(filename)
	if string(contents) != "after" {
		t.Fatal("rejected save modified original")
	}
}

func TestWindowsSecurityNormalizationKeepsProtectionAndACEs(t *testing.T) {
	texts := []string{"D:AI(A;;FA;;;SY)", "D:(A;;FA;;;SY)", "D:P(A;;FA;;;SY)", "D:(A;;FR;;;SY)"}
	var normalized []string
	for _, text := range texts {
		sd, err := windows.SecurityDescriptorFromString(text)
		if err != nil {
			t.Fatal(err)
		}
		if err := normalizeWindowsSecurity(sd); err != nil {
			t.Fatal(err)
		}
		normalized = append(normalized, sd.String())
	}
	if normalized[0] != normalized[1] || normalized[0] == normalized[2] || normalized[0] == normalized[3] {
		t.Fatal("normalization changed actual DACL protection or access entries")
	}
}
