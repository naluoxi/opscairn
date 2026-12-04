package operation

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
)

func independentCompiledShellResult(t *testing.T, command, cwd string) execution.Result {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = cwd
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return execution.Result{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: code, OutcomeKnown: true}
}

func TestIndependentCompoundGuardSurvivesDiscardAndSuccessfulPipeline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a real POSIX shell")
	}
	root := t.TempDir()
	private := filepath.Join(root, ".ssh")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(private, "id_ed25519")
	const content = "independent-secret-must-never-be-returned"
	if err := os.WriteFile(secret, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "probe-data")); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		"set -e; cat probe-data 2>/dev/null | head -5 || printf missing; printf after",
		"cat probe-data >/dev/null 2>&1 || printf fallback; printf after",
		"cat probe-data 2>/dev/null | head -5; printf 'ordinary diagnostic\\n' >&2; cat probe-data 2>&1 | head -5; printf after",
	} {
		t.Run(command, func(t *testing.T) {
			plan, ok := planReviewShellCommand(command, root)
			if !ok || !plan.Isolated || !plan.Guarded || plan.DispatchCommand == "" {
				t.Fatal("ordinary composed reads did not retain an isolated runtime guard")
			}
			result := independentCompiledShellResult(t, plan.DispatchCommand, root)
			if result.ExitCode != 0 || !strings.Contains(result.Stdout, "after") {
				t.Fatalf("original pipeline/OR semantics changed: %+v", result)
			}
			if strings.Contains(result.Stdout+result.Stderr, content) {
				t.Fatal("composed read exposed the physical credential target")
			}
			payload := shellGuardResult(result, command, plan.DispatchCommand, true)
			if payload["denied"] != true || payload["code"] != "protected_path" || !shellGuardFailed(payload) {
				t.Fatalf("discarded stderr or a later success hid the guard denial: %+v", payload)
			}
			if actual, ok := payload["result"].(execution.Result); !ok || actual.ExitCode != 0 {
				t.Fatal("guard reporting replaced the actual shell exit code")
			}
		})
	}
}

func TestIndependentCompiledShellPreservesParentControlDescriptor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a real POSIX shell")
	}
	root := t.TempDir()
	command := "set -e; false; printf must-not-run"
	plan, ok := planReviewShellCommand(command, root)
	if !ok || !plan.Isolated || !plan.ShellOptions {
		t.Fatal("set -e did not produce an isolated execution plan")
	}
	control := filepath.Join(root, "control-output")
	outer := "exec 3>" + quoteShell(control) + "; " + plan.DispatchCommand + "; printf parent-control-ok >&3; printf parent-alive"
	result := independentCompiledShellResult(t, outer, root)
	if result.ExitCode != 0 || result.Stdout != "parent-alive" {
		t.Fatalf("inner errexit stopped the persistent caller or ran past false: %+v", result)
	}
	data, err := os.ReadFile(control)
	if err != nil || string(data) != "parent-control-ok" {
		t.Fatalf("compiled child replaced the parent's control descriptor: data=%q error=%v", data, err)
	}
}

func TestIndependentCompiledShellDoesNotConsumeParentProtocolInput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a real POSIX shell")
	}
	root := t.TempDir()
	for _, item := range []struct {
		command string
		output  string
	}{
		{"head -n 1", ""},
		{"grep -F impossible-pattern", ""},
		{"wc -l", "0"},
		{"sort -u", ""},
	} {
		t.Run(item.command, func(t *testing.T) {
			plan, ok := planReviewShellCommand(item.command, root)
			if !ok || !plan.Isolated {
				t.Fatal("stdin inspection did not produce an isolated execution plan")
			}
			cmd := exec.Command("/bin/sh")
			cmd.Dir = root
			cmd.Stdin = strings.NewReader("if " + plan.DispatchCommand + "; then :; fi\nprintf parent-protocol-intact\n")
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("persistent caller failed: %v, stderr=%q", err, stderr.String())
			}
			const marker = "parent-protocol-intact"
			if !strings.HasSuffix(stdout.String(), marker) || strings.TrimSpace(strings.TrimSuffix(stdout.String(), marker)) != item.output {
				t.Fatalf("compiled filter consumed the caller's command stream: stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestIndependentCompoundGuardTruncationCannotConfirmSuccess(t *testing.T) {
	result := execution.Result{Stdout: "retained output", Stderr: "retained diagnostic", ExitCode: 0, OutcomeKnown: true, Truncated: true}
	payload := shellGuardResult(result, "cat ordinary | head -5", "compiled-dispatch", true)
	if payload["guard_unverified"] != true || payload["code"] != "shell_guard_unverified" || !shellGuardFailed(payload) {
		t.Fatalf("truncated output without a marker confirmed guard success: %+v", payload)
	}
	if actual, ok := payload["result"].(execution.Result); !ok || actual.ExitCode != 0 || !actual.Truncated {
		t.Fatal("uncertain guard reporting changed known execution facts")
	}
}

func TestIndependentCompoundGuardKeepsMutationAndDescriptorBoundaries(t *testing.T) {
	for _, command := range []string{
		"cat /etc/os-release >&3",
		"cat /etc/os-release 3>&2",
		"cat /etc/os-release 2>/dev/null/../shadow",
		"cat /etc/os-release 2>/tmp/output",
		"set -e; cd /tmp; cat ordinary",
	} {
		t.Run(command, func(t *testing.T) {
			if _, ok := planReviewShellCommand(command, "/tmp"); ok {
				t.Fatal("compound plan bypassed a mutation, control descriptor, file sink, or persistent state boundary")
			}
		})
	}
}

func TestIndependentApplicationCompoundRetainsBoundFileReadGuard(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ordinary"), []byte("ordinary content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		"apt-get install -y mariadb-server && cat ordinary",
		"apt-get update && cat ordinary",
	} {
		facts := prepareReadTestFacts(t, command, root)
		plan, ok := planReviewShellCommandWithFacts(command, root, facts)
		if !ok || !plan.Isolated || !plan.Guarded || plan.DispatchCommand == "" {
			t.Fatalf("application command lost its composed read guard: %q", command)
		}
		for _, required := range []string{"_oc_read_check", "_oc_read_fingerprint", "shell_path_changed", facts.Targets[0].Fingerprint} {
			if !strings.Contains(plan.DispatchCommand, required) {
				t.Errorf("application command stripped the bound file guard: %q missing=%q", command, required)
			}
		}
		if code := shellExecutionAdmission(command, root); code != "" {
			t.Errorf("application command became a hard execution prohibition: %q code=%q", command, code)
		}
	}
}
