package operation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShellGuardDeleteProtectsHomeAncestor(t *testing.T) {
	root := t.TempDir()
	homeParent := filepath.Join(root, "homes")
	home := filepath.Join(homeParent, "ordinary-user")
	cwd := filepath.Join(root, "working")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "personal-document")
	if err := os.WriteFile(marker, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	// A nonstandard home location need not contain a known credential filename.
	// The known HOME boundary itself must protect every ancestor from deletion.
	plan := shellCommandPlan{Name: "rm", Options: []string{"-r", "-f"}, Paths: []string{homeParent}, Write: true, Delete: true}
	cmd := exec.Command("/bin/sh", "-c", compileShellPlan(plan, cwd))
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "HOME="+home)
	output, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 125 || !strings.Contains(string(output), "opscairn-denied:shell_delete_scope") {
		t.Errorf("HOME ancestor was not rejected: error=%v output=%q", err, output)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "retained" {
		t.Errorf("delete removed data below physical HOME: %v", err)
	}
}
