//go:build linux || darwin

package aifile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
	"golang.org/x/sys/unix"
)

func TestEditRefusesExistingExtendedAttributesWithoutDroppingThem(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "service.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	before := mustRead(t, filename)
	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const attribute = "user.opscairn_metadata_test"
	if err := unix.Fsetxattr(int(file.Fd()), attribute, []byte("retained"), 0); err != nil {
		t.Skipf("filesystem does not permit a test xattr: %v", err)
	}
	if got := mustRead(t, filename); got.Content != before.Content {
		t.Fatal("non-mutating reads should not discard or expose metadata")
	}
	result, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
	requireCode(t, err, "file_metadata_unsupported")
	if result != nil || *mustRead(t, filename) != *before {
		t.Fatal("unsupported metadata edit changed the original file")
	}
	buffer := make([]byte, 32)
	count, err := unix.Fgetxattr(int(file.Fd()), attribute, buffer)
	if err != nil || string(buffer[:count]) != "retained" {
		t.Fatal("refused edit dropped the original extended attribute")
	}
}

func TestOrdinaryApplicationConfigFilenameCanBeReadAndEdited(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, filename, "port: 3306\n", 0644)
	before := mustRead(t, filename)
	requirePlainEditMetadata(t, filename)
	after, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port: 3307\n"})
	if err != nil || after == nil || after.Content != "port: 3307\n" {
		t.Fatal("ordinary application configuration was blocked by its generic filename", err)
	}
}
