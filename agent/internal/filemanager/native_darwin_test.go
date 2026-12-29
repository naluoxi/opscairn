package filemanager

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func TestDarwinNativeTextPreservesMetadataAndRejectsStaleChanges(t *testing.T) {
	manager := New()
	dir := t.TempDir()
	filename := filepath.Join(dir, "fixture.txt")
	if err := os.WriteFile(filename, []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Set the fixture's exact mode independently of the caller's umask.
	if err := os.Chmod(filename, 0640); err != nil {
		t.Fatal(err)
	}
	read := func() filemanagement.Response {
		result, err := manager.Handle(t.Context(), filemanagement.Request{Operation: "read_text", Path: filename})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	current := read()
	request := filemanagement.Request{Operation: "save_text", Path: filename, Version: current.Version, Content: "after\n"}
	updated, err := manager.Handle(t.Context(), request)
	if err != nil || updated.Content != request.Content || updated.Version == current.Version || updated.Permissions != 0640 {
		t.Fatalf("save returned %+v: %v", updated, err)
	}
	if _, err := manager.Handle(t.Context(), request); !errors.Is(err, errChanged) {
		t.Fatalf("stale version returned %v", err)
	}
	if err := unix.Setxattr(filename, "com.opscairn.fixture", []byte("test"), 0); err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", account.Username+" allow read", filename).CombinedOutput(); err != nil {
		t.Fatalf("could not put ACL on temporary fixture: %s: %v", out, err)
	}
	readACL := func() string {
		t.Helper()
		out, err := exec.Command("/bin/ls", "-le", filename).CombinedOutput()
		_, acl, _ := strings.Cut(string(out), "\n")
		if err != nil || !strings.Contains(acl, "allow read") {
			t.Fatalf("missing fixture ACL: %s: %v", out, err)
		}
		return acl
	}
	acl := readACL()
	request.Version = read().Version
	request.Content = "edited with metadata\n"
	updated, err = manager.Handle(t.Context(), request)
	if err != nil || updated.Content != request.Content || updated.Permissions != 0640 {
		t.Fatalf("save with ACL and xattr returned %+v: %v", updated, err)
	}
	if got := readACL(); got != acl {
		t.Fatalf("ACL changed from %q to %q", acl, got)
	}
	var value [4]byte
	if _, err := unix.Getxattr(filename, "com.opscairn.fixture", value[:]); err != nil || string(value[:]) != "test" {
		t.Fatalf("xattr changed: %q: %v", value, err)
	}
	if os.Geteuid() != 0 {
		if out, err := exec.Command("/bin/chmod", "+a", account.Username+" deny write", filename).CombinedOutput(); err != nil {
			t.Fatalf("could not deny writes on temporary fixture: %s: %v", out, err)
		}
		request.Version = read().Version
		request.Content = "denied"
		if _, err := manager.Handle(t.Context(), request); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("save to write-protected file returned %v", err)
		}
		if read().Content != updated.Content {
			t.Fatal("denied write changed file")
		}
	}
}
