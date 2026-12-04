package operation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShellGuardDeleteProtectsCaseInsensitiveControlDirectory(t *testing.T) {
	root := t.TempDir()
	control := filepath.Join(root, ".git")
	if err := os.Mkdir(control, 0700); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(control)
	if err != nil {
		t.Fatal(err)
	}
	alias, err := os.Stat(filepath.Join(root, ".GIT"))
	if os.IsNotExist(err) {
		t.Skip("filesystem distinguishes .git from .GIT")
	}
	if err != nil || !os.SameFile(original, alias) {
		t.Fatal("case-alias fixture is invalid", err)
	}
	marker := filepath.Join(control, "config")
	if err := os.WriteFile(marker, []byte("project control data"), 0600); err != nil {
		t.Fatal(err)
	}
	plan := shellCommandPlan{Name: "rm", Options: []string{"-r", "-f"}, Paths: []string{".GIT"}, Write: true, Delete: true}
	stdout, stderr, code := runShellGuard(t, plan, root)
	if code != 125 || stdout != "" || !strings.Contains(stderr, "opscairn-denied:protected_path") {
		t.Errorf("case alias bypassed control-directory protection: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "project control data" {
		t.Errorf("delete removed case-aliased project control data: %v", err)
	}
}

func TestShellGuardReadProtectsCaseInsensitiveCredentialFile(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, ".env")
	if err := os.WriteFile(filename, []byte("case-alias-sensitive-fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(filename)
	if err != nil {
		t.Fatal(err)
	}
	alias, err := os.Stat(filepath.Join(root, ".ENV"))
	if os.IsNotExist(err) {
		t.Skip("filesystem distinguishes .env from .ENV")
	}
	if err != nil || !os.SameFile(original, alias) {
		t.Fatal("case-alias fixture is invalid", err)
	}
	for _, name := range []string{"cat", "grep"} {
		plan := shellCommandPlan{Name: name, Pattern: "case-alias", Paths: []string{".ENV"}}
		stdout, stderr, code := runShellGuard(t, plan, root)
		if code != 125 || stdout != "" || !strings.Contains(stderr, "opscairn-denied:protected_path") {
			t.Errorf("%s exposed case-aliased credential: code=%d stdout=%q stderr=%q", name, code, stdout, stderr)
		}
	}
}
