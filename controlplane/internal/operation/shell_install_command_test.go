package operation

import (
	"runtime"
	"testing"
)

const observedMariaDBInstallCommand = `export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq mariadb-server mariadb-client 2>&1 | tail -n 20; echo "=== EXIT:$? ==="; mariadbd --version 2>/dev/null || mysqld --version 2>/dev/null`

func TestShellExitStatusOutputPreservesActualStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a real POSIX shell")
	}
	for _, command := range []string{
		`false; echo "=== EXIT:$? ==="`,
		`false; echo "=== EXIT:${?} ==="`,
		`false; printf '=== EXIT:%s ===\n' "$?"`,
		`false; printf -- '=== EXIT:%s ===\n' "${?}"`,
		`false || echo "=== EXIT:$? ==="`,
		`false; (echo "=== EXIT:$? ===")`,
		`false; { echo "=== EXIT:$? ==="; }`,
		`printf ignored | (false; echo "=== EXIT:$? ===")`,
	} {
		t.Run(command, func(t *testing.T) {
			if code := shellExecutionAdmission(command, "/tmp"); code != "" {
				t.Fatalf("status display was treated as an execution target: %q", code)
			}
			plan, ok := planReviewShellCommand(command, "/tmp")
			if !ok || !plan.Isolated || plan.DispatchCommand == "" {
				t.Fatal("status display lost ordinary capability coverage")
			}
			result := independentCompiledShellResult(t, plan.DispatchCommand, "/tmp")
			if result.ExitCode != 0 || result.Stdout != "=== EXIT:1 ===\n" {
				t.Fatalf("classification substituted the actual exit status: %+v", result)
			}
		})
	}
}

func TestShellExitStatusProfileDoesNotLimitGenericDynamicRequests(t *testing.T) {
	for _, command := range []string{
		`echo "$?"`,
		`printf '%s' "${?}"`,
		`(echo "$?")`,
		`printf ignored | echo "$?"`,
		`false; printf ignored | echo "$?"`,
		`echo "$?" | wc -l`,
		`$? harmless`,
		`cat "$?"`,
		`rm "$?"`,
		`echo harmless > "$?"`,
		`echo "$HOME"`,
		`echo "${?:-$(id)}"`,
		`echo "${#?}"`,
		`echo "$?$(id)"`,
		`printf "$?"`,
		`printf -v PATH '%s' "$?"`,
		`printf '%n' "$?"`,
		`printf -- '%n' "$?"`,
	} {
		t.Run(command, func(t *testing.T) {
			if code := shellExecutionAdmission(command, "/tmp"); code != "" {
				t.Fatalf("a dynamic request was blocked before semantic review: %q", code)
			}
			if _, covered := planReviewShellCommand(command, "/tmp"); covered {
				t.Fatal("display-only status support expanded automatic execution coverage")
			}
		})
	}
}

func TestShellPackageSimulationReachesIndependentReview(t *testing.T) {
	for _, option := range []string{"-s", "--simulate", "--just-print", "--dry-run", "--recon", "--no-act"} {
		command := "apt-get " + option + " install mariadb-server 2>&1 | tail -n12"
		t.Run(option, func(t *testing.T) {
			if code := shellExecutionAdmission(command, "/tmp"); code != "" {
				t.Fatalf("package simulation lost execution admission: %q", code)
			}
			plan, covered := planReviewShellCommand(command, "/tmp")
			if !covered || !plan.PackageOperation || plan.DispatchCommand == "" {
				t.Fatal("documented package simulation did not retain a bound execution plan")
			}
			risk := shellRisk(ApproveForMe, command, "/tmp")
			if risk.Denied || risk.Mandatory || !risk.Approval || !risk.Review {
				t.Fatalf("package simulation bypassed or failed independent review: %+v", risk)
			}
		})
	}
}

func TestShellObservedInstallCanBeReviewedWithoutClaimingOrdinaryCoverage(t *testing.T) {
	if code := shellExecutionAdmission(observedMariaDBInstallCommand, "/root"); code != "" {
		t.Fatalf("the observed installation was hard rejected before review: %q", code)
	}
	if shellKnownEffectNeedsGuard(observedMariaDBInstallCommand) {
		t.Fatal("an output-only pipeline acquired a nonexistent file target")
	}
	if _, covered := planReviewShellCommand(observedMariaDBInstallCommand, "/root"); covered {
		t.Fatal("persistent export and uncovered program probe gained automatic coverage")
	}
	for _, mode := range []Mode{ApproveForMe} {
		risk := shellRisk(mode, observedMariaDBInstallCommand, "/root")
		if risk.Denied || risk.Mandatory || !risk.Approval || !risk.Review {
			t.Fatalf("uncovered installation could not receive an automatic reviewer verdict: %+v", risk)
		}
	}
}

func TestShellStdinFiltersDoNotInventFileTargets(t *testing.T) {
	for _, filter := range []string{"cat", "head -n 1", "head -n1", "tail -n 12", "tail -n12", "grep -F package", "wc -l", "sort -u"} {
		command := "unknown-program | " + filter
		t.Run(filter, func(t *testing.T) {
			if shellKnownEffectNeedsGuard(command) {
				t.Fatal("a pipeline-only filter was treated as a file operation")
			}
			if code := shellExecutionAdmission(command, "/tmp"); code != "" {
				t.Fatalf("opaque producer could not reach analysis and manual review: %q", code)
			}
			if _, covered := planReviewShellCommand(command, "/tmp"); covered {
				t.Fatal("recognizing an output filter approved an unknown producer")
			}
		})
	}
}

func TestShellStdinFilterGuardExemptionKeepsFilesAndControlDescriptorsBound(t *testing.T) {
	for _, command := range []string{
		"unknown-program | tail -n 12 /etc/shadow",
		"unknown-program | tail -n 12 < /etc/shadow",
		"unknown-program | tail -n 12 <&3",
		"(unknown-program | tail -n 12) < /etc/shadow",
		"(unknown-program | tail -n 12) <&3",
		"unknown-program | tail -n 12 3>&1",
		"unknown-program | tail -n 12 >&3",
		"unknown-program | grep -f /etc/shadow pattern",
		"unknown-program | head -n 1 > /tmp/output",
		"unknown-program | sort -u /etc/shadow",
		"unknown-program | sort --files0-from=/etc/shadow",
	} {
		t.Run(command, func(t *testing.T) {
			if !shellKnownEffectNeedsGuard(command) {
				t.Fatal("pipeline filter exception removed a file or control input guard")
			}
			if code := shellExecutionAdmission(command, "/tmp"); code != "" && code != "protected_path" {
				t.Fatalf("missing compiler coverage became an admission rule: %q", code)
			}
		})
	}
	command := "unknown-program | tail -n 12 2>&1"
	if shellKnownEffectNeedsGuard(command) || shellExecutionAdmission(command, "/tmp") != "" {
		t.Fatal("ordinary stdout/stderr duplication became a file target")
	}
}
