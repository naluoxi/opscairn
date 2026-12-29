package aifile

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
	"golang.org/x/sys/unix"
)

func testPOSIXACL(t *testing.T, filename, attribute string) []byte {
	t.Helper()
	// Linux's version-2 ACL xattr: owner, named user, group, mask and other.
	entries := []struct {
		tag, permission uint16
		id              uint32
	}{
		{1, 6, ^uint32(0)}, {2, 4, 12345}, {4, 0, ^uint32(0)}, {16, 4, ^uint32(0)}, {32, 0, ^uint32(0)},
	}
	value := make([]byte, 4+8*len(entries))
	binary.LittleEndian.PutUint32(value, 2)
	for index, entry := range entries {
		offset := 4 + index*8
		binary.LittleEndian.PutUint16(value[offset:], entry.tag)
		binary.LittleEndian.PutUint16(value[offset+2:], entry.permission)
		binary.LittleEndian.PutUint32(value[offset+4:], entry.id)
	}
	if err := unix.Setxattr(filename, attribute, value, 0); err != nil {
		t.Skipf("filesystem does not permit the real POSIX ACL fixture: %v", err)
	}
	return value
}

func TestEditPreservesLinuxPOSIXACL(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "service.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	want := testPOSIXACL(t, filename, "system.posix_acl_access")
	before := mustRead(t, filename)
	result, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
	if err != nil || result.Content != "port = 3307\n" || *mustRead(t, filename) != *result {
		t.Fatal("edit failed with a POSIX ACL", err)
	}
	got := make([]byte, len(want))
	n, err := unix.Getxattr(filename, "system.posix_acl_access", got)
	if err != nil || n != len(want) || !bytes.Equal(got, want) {
		t.Fatal("access ACL changed", err)
	}
}

func TestInheritedACLOnlyBlocksCreation(t *testing.T) {
	directory := t.TempDir()
	filename := filepath.Join(directory, "service.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	before := mustRead(t, filename)
	testPOSIXACL(t, directory, "system.posix_acl_default")
	if _, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: "updated"}); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(directory, "new.cnf")
	_, err := Edit(execution.FileRequest{Path: newPath, Expected: mustRead(t, newPath), Content: "new"})
	requireCode(t, err, "file_metadata_unsupported")
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatal("a staging inode's inherited ACL was published", err)
	}
}
