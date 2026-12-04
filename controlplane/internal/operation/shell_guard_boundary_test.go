package operation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShellGuardRecursiveDeleteProtectsSensitiveDescendants(t *testing.T) {
	for _, basename := range []string{
		".pgpass", ".netrc", ".my.cnf", ".bash_history", ".zsh_history",
		"id_rsa", "id_ed25519", "credentials", "credentials.json", "secrets",
		"secrets.local", "private.key", "certificate.p12", "certificate.pfx",
	} {
		t.Run(basename, func(t *testing.T) {
			root := t.TempDir()
			directory := filepath.Join(root, "ordinary")
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
			filename := filepath.Join(directory, basename)
			if err := os.WriteFile(filename, []byte("protected fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			plan := shellCommandPlan{Name: "rm", Write: true, Delete: true, Options: []string{"-r", "-f"}, Paths: []string{"ordinary"}}
			stdout, stderr, code := runShellGuard(t, plan, root)
			if code != 125 || stdout != "" || !strings.Contains(stderr, "opscairn-denied:protected_path") {
				t.Errorf("protected descendant did not stop deletion: code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			if data, err := os.ReadFile(filename); err != nil || string(data) != "protected fixture" {
				t.Errorf("recursive delete removed the protected descendant: %v", err)
			}
		})
	}
}

func TestShellGuardMkdirPreflightChecksEveryMissingComponent(t *testing.T) {
	root := t.TempDir()
	plan := shellCommandPlan{Name: "mkdir", Write: true, Options: []string{"-p"}, Paths: []string{"new/config.yaml/child"}}
	_, stderr, code := runShellGuard(t, plan, root)
	if code != 125 || !strings.Contains(stderr, "opscairn-denied:protected_path") {
		t.Fatalf("protected intermediate component did not stop mkdir: code=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Fatal("mkdir created the first parent before checking the protected missing component")
	}
}

func TestShellGuardDeleteScopeUsesPhysicalCWD(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "physical")
	cwd := filepath.Join(directory, "working")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(cwd, alias); err != nil {
		t.Fatal(err)
	}
	plan := shellCommandPlan{Name: "rm", Write: true, Delete: true, Options: []string{"-r", "-f"}, Paths: []string{directory}}
	_, stderr, code := runShellGuard(t, plan, alias)
	if code != 125 || !strings.Contains(stderr, "opscairn-denied:shell_delete_scope") {
		t.Errorf("physical CWD ancestor did not stop deletion: code=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(cwd); err != nil {
		t.Errorf("delete removed the physical CWD: %v", err)
	}
}

func TestShellGuardDeleteScopeUsesPhysicalHome(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "physical-home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "home-alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	plan := shellCommandPlan{Name: "rm", Write: true, Delete: true, Options: []string{"-r", "-f"}, Paths: []string{home}}
	cmd := exec.Command("/bin/sh", "-c", compileShellPlan(plan, root))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "HOME="+alias)
	output, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 125 || !strings.Contains(string(output), "opscairn-denied:shell_delete_scope") {
		t.Errorf("physical HOME did not stop deletion: error=%v output=%q", err, output)
	}
	if _, err := os.Stat(home); err != nil {
		t.Errorf("delete removed the physical HOME: %v", err)
	}
}
