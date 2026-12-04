package aifile

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
)

func TestEditRefusesDarwinACLIndependentlyOfXattrs(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "service.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := supportedDarwinACL(int(file.Fd())); err != nil {
		t.Fatal("ordinary file unexpectedly had an extended ACL", err)
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/bin/chmod", "+a", current.Username+" allow read", filename).CombinedOutput(); err != nil {
		t.Fatalf("could not construct a real Darwin ACL: %v %s", err, output)
	}
	// This fd-specific ACL detector is independent of listxattr, where Darwin
	// reports provenance but does not report the extended-security ACL itself.
	requireCode(t, supportedDarwinACL(int(file.Fd())), "file_metadata_unsupported")
	before := mustRead(t, filename)
	result, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
	requireCode(t, err, "file_metadata_unsupported")
	if result != nil || *mustRead(t, filename) != *before {
		t.Fatal("ACL-bearing file was replaced")
	}
	requireCode(t, supportedDarwinACL(int(file.Fd())), "file_metadata_unsupported")
}
