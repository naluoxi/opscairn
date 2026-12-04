package operation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runShellGuard(t *testing.T, plan shellCommandPlan, cwd string) (string, string, int) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", compileShellPlan(plan, cwd))
	cmd.Dir = cwd
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return stdout.String(), stderr.String(), exit.ExitCode()
	}
	t.Fatal(err)
	return "", "", -1
}

func TestShellGuardRunsOrdinaryFileOperations(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(root, "first file")
	second := filepath.Join(root, "second")
	if err := os.WriteFile(first, []byte("ok\nerror one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("error two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		name string
		plan shellCommandPlan
		want string
	}{
		{"cat", shellCommandPlan{Name: "cat", Paths: []string{first, second}}, "ok\nerror one\nerror two\n"},
		{"grep", shellCommandPlan{Name: "grep", Pattern: "error", Paths: []string{first}}, "error one\n"},
		{"grep multiple", shellCommandPlan{Name: "grep", Pattern: "error", Paths: []string{first, second}}, first + ":error one\n" + second + ":error two\n"},
		{"grep option", shellCommandPlan{Name: "grep", Options: []string{"-n"}, Pattern: "error", Paths: []string{first}}, "2:error one\n"},
		{"touch", shellCommandPlan{Name: "touch", Write: true, Paths: []string{"created"}}, ""},
		{"mkdir", shellCommandPlan{Name: "mkdir", Write: true, Paths: []string{"directory"}}, ""},
		{"mkdir parents", shellCommandPlan{Name: "mkdir", Write: true, Options: []string{"-p"}, Paths: []string{"nested/child"}}, ""},
		{"scoped rm", shellCommandPlan{Name: "rm", Write: true, Delete: true, Options: []string{"-r", "-f"}, Paths: []string{"nested"}}, ""},
	} {
		t.Run(item.name, func(t *testing.T) {
			out, stderr, code := runShellGuard(t, item.plan, root)
			if code != 0 || out != item.want || stderr != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, "created")); err != nil {
		t.Fatal("touch did not create its file", err)
	}
	if _, err := os.Stat(filepath.Join(root, "directory")); err != nil {
		t.Fatal("mkdir did not create its directory", err)
	}
	if _, err := os.Stat(filepath.Join(root, "nested")); !os.IsNotExist(err) {
		t.Fatal("scoped rm did not remove its directory", err)
	}
}

func TestShellGuardResolvesLinksBeforeAccess(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private", ".ssh")
	if err := os.MkdirAll(filepath.Join(private, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(private, "id_rsa")
	if err := os.WriteFile(secret, []byte("must-never-be-returned"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(private, "child"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, plan := range []shellCommandPlan{
		{Name: "cat", Paths: []string{"alias/../id_rsa"}},
		{Name: "grep", Pattern: "never", Paths: []string{"alias/../id_rsa"}},
		{Name: "touch", Write: true, Paths: []string{"alias/../new"}},
		{Name: "mkdir", Write: true, Options: []string{"-p"}, Paths: []string{"alias/new/child"}},
		{Name: "rm", Write: true, Delete: true, Options: []string{"-r", "-f"}, Paths: []string{"private"}},
	} {
		out, stderr, code := runShellGuard(t, plan, root)
		if code != 125 || out != "" || !strings.Contains(stderr, "opscairn-denied:protected_path") {
			t.Fatalf("%s bypassed physical path protection: code=%d stdout=%q stderr=%q", plan.Name, code, out, stderr)
		}
	}
	if data, err := os.ReadFile(secret); err != nil || string(data) != "must-never-be-returned" {
		t.Fatal("guard modified the protected file", err)
	}
	if _, err := os.Stat(filepath.Join(private, "new")); !os.IsNotExist(err) {
		t.Fatal("guard wrote through the symlink parent", err)
	}
	// rm removes this final symlink itself; it must not follow it into .ssh.
	if err := os.Symlink(private, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := runShellGuard(t, shellCommandPlan{Name: "rm", Write: true, Delete: true, Options: []string{"-r", "-f"}, Paths: []string{"link"}}, root)
	if code != 0 || out != "" || stderr != "" {
		t.Fatalf("scoped symlink removal failed: code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if _, err := os.ReadFile(secret); err != nil {
		t.Fatal("rm followed the final symlink", err)
	}
}

func TestShellGuardChecksEveryTargetBeforeWriting(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	plan := shellCommandPlan{Name: "touch", Write: true, Paths: []string{"must-not-exist", ".git/config"}}
	_, stderr, code := runShellGuard(t, plan, root)
	if code != 125 || !strings.Contains(stderr, "opscairn-denied:protected_path") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatal("first target changed before all targets were checked", err)
	}
}
