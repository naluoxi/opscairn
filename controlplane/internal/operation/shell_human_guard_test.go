package operation

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestShellExactFileMetadataIsNotAFileEffect(t *testing.T) {
	for _, program := range []string{"cat", "grep", "head", "tail", "wc", "sort", "sed", "find", "cp", "rm", "chmod", "dd"} {
		for _, flag := range []string{"--help", "--version"} {
			command := program + " " + flag
			t.Run(command, func(t *testing.T) {
				if shellKnownEffectNeedsGuard(command) {
					t.Fatal("standalone metadata was treated as a file operand or effect")
				}
				for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
					risk := routingContractRisk(mode, command)
					if risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
						t.Errorf("metadata changed ordinary %s routing: %+v", mode, risk)
					}
				}
			})
		}
	}
	for _, command := range []string{"rm --version /tmp/file", "head --help /tmp/file", "sed --version -i file", "sort --version=custom", "sort -V"} {
		if !shellKnownEffectNeedsGuard(command) {
			t.Errorf("metadata exemption hid another operand or effect: %q", command)
		}
		if _, covered := planReviewShellCommand(command, "/tmp"); covered {
			t.Errorf("metadata exemption expanded automatic coverage: %q", command)
		}
	}
}

func makeOpaqueProbe(t *testing.T, directory, body string) string {
	t.Helper()
	filename := filepath.Join(directory, "opaque-probe")
	if err := os.WriteFile(filename, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return quoteShell(filename)
}

func TestHumanGuardedCompilerKeepsOpaqueCallsAndBoundReadsSeparate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a real POSIX shell")
	}
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "ordinary"), []byte("ordinary contents\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opaque := makeOpaqueProbe(t, directory, `printf 'opaque:%s\n' "$1"`)
	command := opaque + " before; cat ordinary; " + opaque + " after"
	facts := prepareReadTestFacts(t, command, directory)
	if len(facts.Targets) != 1 || facts.Targets[0].Path != "ordinary" {
		t.Fatal("opaque composition lost its independently prepared read target")
	}
	if _, automatic := planReviewShellCommandWithFacts(command, directory, facts); automatic {
		t.Fatal("human guarded compilation widened automatic capability coverage")
	}
	for _, mode := range []Mode{RequestApproval, ApproveForMe} {
		if code := shellExecutionAdmission(command, directory); code != "" {
			t.Fatalf("guarded opaque composition was rejected before review: %s", code)
		}
		risk := shellRiskWithFacts(mode, command, directory, facts)
		if risk.Denied || risk.Mandatory || risk.Review != (mode != RequestApproval) || !risk.Approval {
			t.Errorf("opaque call did not retain semantic review in %s: %+v", mode, risk)
		}
	}
	plan, ok := planHumanGuardedShellCommandWithFacts(command, directory, facts)
	if !ok || !plan.Isolated || !plan.Guarded || !strings.Contains(plan.DispatchCommand, facts.Targets[0].Fingerprint) {
		t.Fatal("human plan lost the consumption fingerprint or guard")
	}
	result := independentCompiledShellResult(t, plan.DispatchCommand, directory)
	if result.ExitCode != 0 || result.Stdout != "opaque:before\nordinary contents\nopaque:after\n" {
		t.Fatalf("human plan changed opaque calls or read order: %+v", result)
	}
}

func TestHumanGuardedCompilerReportsDeniedReadDespiteLaterOpaqueSuccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a real POSIX shell")
	}
	directory := t.TempDir()
	ordinary := filepath.Join(directory, "ordinary")
	if err := os.WriteFile(ordinary, []byte("ordinary contents\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opaque := makeOpaqueProbe(t, directory, `printf 'opaque:%s\n' "$1"`)
	command := opaque + " before; cat ordinary 2>/dev/null | head -n1 || printf fallback; " + opaque + " after"
	facts := prepareReadTestFacts(t, command, directory)
	plan, ok := planHumanGuardedShellCommandWithFacts(command, directory, facts)
	if !ok {
		t.Fatal("cannot compile bound human composition")
	}
	privateDirectory := filepath.Join(directory, ".ssh")
	if err := os.Mkdir(privateDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(privateDirectory, "id_ed25519")
	const sensitive = "guarded-private-content-must-not-be-emitted"
	if err := os.WriteFile(secret, []byte(sensitive), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ordinary); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, ordinary); err != nil {
		t.Fatal(err)
	}
	result := independentCompiledShellResult(t, plan.DispatchCommand, directory)
	if result.ExitCode != 0 || !strings.Contains(result.Stdout, "opaque:after") || strings.Contains(result.Stdout+result.Stderr, sensitive) {
		t.Fatalf("guard changed shell status/order or exposed the private referent: %+v", result)
	}
	payload := shellGuardResult(result, command, plan.DispatchCommand, true)
	if payload["denied"] != true || payload["code"] != "protected_path" {
		t.Fatalf("a later opaque success or pipeline hid guard denial: %+v", payload)
	}
}

func TestHumanGuardedCompilerDoesNotConsumeParentInputOrControlFD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a real POSIX shell")
	}
	directory := t.TempDir()
	opaque := makeOpaqueProbe(t, directory, `cat; printf 'opaque-done\n'`)
	for _, filter := range []string{"tail -n12", "sort -u"} {
		t.Run(filter, func(t *testing.T) {
			command := opaque + "; " + filter
			plan, ok := planHumanGuardedShellCommand(command, directory)
			if !ok || !plan.Isolated || plan.DispatchCommand == "" {
				t.Fatal("human control-input guard unavailable")
			}
			if code := shellExecutionAdmission(command, directory); code != "" {
				t.Fatalf("a prepared stdin guard still became a hard rejection: %s", code)
			}
			control := filepath.Join(directory, "control")
			script := "exec 3>" + quoteShell(control) + "; if " + plan.DispatchCommand + "; then :; fi\nprintf parent-control >&3\nprintf parent-protocol-intact\n"
			cmd := exec.Command("/bin/sh")
			cmd.Dir, cmd.Stdin = directory, strings.NewReader(script)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil || stdout.String() != "opaque-done\nparent-protocol-intact" {
				t.Fatalf("human child read the protocol stream or changed its caller: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			}
			content, err := os.ReadFile(control)
			if err != nil || string(content) != "parent-control" {
				t.Fatal("human child replaced the parent control descriptor")
			}
		})
	}
}

func TestHumanGuardedCompilerCoverageDoesNotRestrictGenericShell(t *testing.T) {
	for _, command := range []string{
		"cat /tmp/ordinary; export VARIABLE=kept; unknown-program",
		"cat /tmp/ordinary; cd /tmp; unknown-program",
		"cat /tmp/ordinary; unknown-program > /tmp/output",
		"cat /tmp/ordinary; unknown-program 3>&2",
		"cat /tmp/ordinary; sh -c 'cat /tmp/another'",
		"cat /tmp/ordinary; for item in literal; do unknown-program; done",
		"cat /tmp/ordinary; unknown-program &",
		"cat /tmp/ordinary; printf -v PATH /tmp",
	} {
		if _, covered := planHumanGuardedShellCommand(command, "/tmp"); covered {
			t.Errorf("human fallback lost a guard or silently changed parent-state semantics: %q", command)
		}
		if code := shellExecutionAdmission(command, "/tmp"); code != "" {
			t.Errorf("compiler coverage withheld review of an original Shell request: %q code=%q", command, code)
		}
	}
}
