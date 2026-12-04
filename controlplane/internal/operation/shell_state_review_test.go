package operation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShellOrdinaryCommandsRemainReviewEligible(t *testing.T) {
	for _, command := range []string{"id; hostname", "uname -a", "apt-get update"} {
		risk := shellRisk(ApproveForMe, command, "/tmp")
		if !risk.Review || risk.Mandatory || risk.Denied {
			t.Fatalf("ordinary command blocked semantic review: %q %+v", command, risk)
		}
	}
	for _, command := range []string{"printf '%s' \"$HOME\"", "cat \"$FILE\"", "PATH=/tmp id"} {
		if code := shellExecutionAdmission(command, "/tmp"); code != "" {
			t.Errorf("ordinary expansion/state was blocked before review: %q code=%q", command, code)
		}
	}
}

const observedLatestShellProbe = `cat /etc/os-release; echo "---"; uname -a; echo "---"; ps -p 1 -o comm=; echo "---"; ip -o -4 addr show; echo "---"; ip route; echo "---"; df -h / ; echo "---"; command -v mariadbd mysqld mariadb mysql 2>/dev/null; echo "---"; dpkg -l | grep -i -E 'mariadb|mysql' | head -20`

func TestShellLatestObservedProbeRetainsReadBinding(t *testing.T) {
	facts := ShellReviewFacts{Targets: []ShellTargetReviewFact{{Path: "/etc/os-release", Fingerprint: strings.Repeat("a", 64)}}}
	names, ok := shellReadTargetNames(observedLatestShellProbe, "/tmp")
	if !ok || len(names) != 1 || names[0] != "/etc/os-release" {
		t.Fatalf("read target lost: %q %t", names, ok)
	}
	if code := shellExecutionAdmission(observedLatestShellProbe, "/tmp"); code != "" {
		t.Fatalf("observed read-only probe refused: %s", code)
	}
	plan, ok := planReviewShellCommandWithFacts(observedLatestShellProbe, "/tmp", facts)
	if !ok || !plan.Isolated || !plan.Guarded || plan.DispatchCommand == "" || plan.GuardUnavailable {
		t.Fatal("observed probe lacks a complete isolated guarded plan")
	}
	for _, required := range []string{"/bin/sh -p -c", strings.Repeat("a", 64), "_oc_read_fingerprint"} {
		if !strings.Contains(plan.DispatchCommand, required) {
			t.Errorf("compiled probe lost %s", required)
		}
	}
	if risk := shellRiskWithFacts(ApproveForMe, observedLatestShellProbe, "/tmp", facts); !risk.Review || risk.Mandatory || risk.Denied {
		t.Fatalf("observed probe did not reach the reviewer: %+v", risk)
	}
}

func TestShellIsolatedOrdinaryCommandKeepsParentState(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	plan, ok := planReviewShellCommand("printf continued", child)
	if !ok || !plan.Isolated || !strings.Contains(plan.DispatchCommand, "/bin/sh -p -c") {
		t.Fatal("literal ordinary command was not isolated")
	}
	script := "cd " + quoteShell(child) + "; export OC_APP_ENV=kept; OC_LOCAL=local; opscairn_missing_command 2>/dev/null; " + plan.DispatchCommand + "; printf '\\n%s:%s:%s' \"$OC_APP_ENV\" \"$OC_LOCAL\" \"$PWD\""
	result := independentCompiledShellResult(t, script, root)
	if result.ExitCode != 0 || result.Stdout != "continued\nkept:local:"+child {
		t.Fatalf("failure recovery changed the parent state: %+v", result)
	}
}

func TestShellIsolatedOrdinaryCommandIgnoresImportedFunctionsAndShadowPATH(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("requires Bash to export a function for the imported-function regression")
	}
	root := t.TempDir()
	shadow := filepath.Join(root, "id")
	if err := os.WriteFile(shadow, []byte("#!/bin/sh\nprintf shadow-executed\n"), 0700); err != nil {
		t.Fatal(err)
	}
	plan, ok := planReviewShellCommand("id -u; printf '\\nordinary'", root)
	if !ok || !plan.Isolated {
		t.Fatal("ordinary literal plan was not isolated")
	}
	script := "printf() { builtin printf imported-function-executed; }; export -f printf; PATH=" + quoteShell(root) + "; export PATH; " + plan.DispatchCommand
	output, err := exec.Command("/bin/bash", "-c", script).CombinedOutput()
	if err != nil || strings.Contains(string(output), "shadow-executed") || strings.Contains(string(output), "imported-function-executed") || !strings.HasSuffix(string(output), "\nordinary") {
		t.Fatalf("controlled child inherited function or PATH lookup state: %q %v", output, err)
	}
}

func TestShellLiteralRelativeCDKeepsOriginalSessionDirectory(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"cd child", "cd .."} {
		for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
			risk := shellRisk(mode, command, root)
			if risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
				t.Errorf("literal cd did not follow normal route: %s %q %+v", mode, command, risk)
			}
		}
		plan, ok := planReviewShellCommand(command, root)
		if !ok || plan.Isolated || plan.DispatchCommand != "" {
			t.Fatalf("cd was moved out of the original shell: %q %+v", command, plan)
		}
	}
	next, ok := planReviewShellCommand("pwd", child)
	if !ok || !next.Isolated {
		t.Fatal("subsequent pwd lacks its bound directory")
	}
	result := independentCompiledShellResult(t, "export OC_APP_ENV=kept; cd child; "+next.DispatchCommand+"; printf '%s:%s' \"$PWD\" \"$OC_APP_ENV\"", root)
	physicalChild, err := filepath.EvalSymlinks(child)
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 || result.Stdout != physicalChild+"\n"+child+":kept" {
		t.Fatalf("cd/pwd did not preserve the original CWD/environment: %+v", result)
	}
	if risk := shellRisk(ApproveForMe, "cd -", root); risk.Mandatory || risk.Denied || !risk.Approval || !risk.Review {
		t.Fatalf("OLDPWD-dependent cd did not retain semantic review: %+v", risk)
	}
}
