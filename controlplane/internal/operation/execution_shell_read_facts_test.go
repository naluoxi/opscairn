package operation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func prepareReadTestFacts(t *testing.T, command, cwd string) ShellReviewFacts {
	t.Helper()
	filenames, ok := shellReadTargetNames(command, cwd)
	if !ok || len(filenames) == 0 {
		t.Fatal("read plan did not expose its physical targets")
	}
	var facts ShellReviewFacts
	for _, filename := range filenames {
		probe, ok := ShellReadTargetSnapshotCommand(filename, cwd)
		if !ok {
			t.Fatal("read target has no snapshot primitive")
		}
		fingerprint, ok := shellProbeFingerprint(runFactsTestCommand(t, probe))
		if !ok {
			t.Fatal("real metadata probe did not establish the read target")
		}
		facts.Targets = append(facts.Targets, ShellTargetReviewFact{Path: filename, Fingerprint: fingerprint})
	}
	return facts
}

func TestPreparedShellReadsRejectReplacement(t *testing.T) {
	for _, command := range []string{"cat ordinary.txt", "grep line ordinary.txt", "sed -n '1,2p' ordinary.txt"} {
		t.Run(command, func(t *testing.T) {
			cwd := t.TempDir()
			filename := filepath.Join(cwd, "ordinary.txt")
			if err := os.WriteFile(filename, []byte("line one\nline two\n"), 0600); err != nil {
				t.Fatal(err)
			}
			facts := prepareReadTestFacts(t, command, cwd)
			plan, ok := planShellCommand(command)
			if !ok {
				t.Fatal("missing read command plan")
			}
			guarded := compileShellPlanWithFacts(plan, cwd, facts)
			if result := runFactsTestCommand(t, guarded); result.ExitCode != 0 || !strings.Contains(result.Stdout, "line one") {
				t.Fatalf("unchanged bound read failed: %+v", result)
			}
			if err := os.Rename(filename, filename+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filename, []byte("replacement material\n"), 0600); err != nil {
				t.Fatal(err)
			}
			result := runFactsTestCommand(t, guarded)
			payload := shellGuardResult(result, command, guarded)
			if !shellGuardFailed(payload) || payload["code"] != "shell_path_changed" || result.Stdout != "" {
				t.Fatalf("prepared read accepted a replacement: %+v %+v", result, payload)
			}
			missing := compileShellPlanWithFacts(plan, cwd, ShellReviewFacts{})
			result = runFactsTestCommand(t, missing)
			if payload := shellGuardResult(result, command, missing); !shellGuardFailed(payload) || payload["code"] != "shell_path_unverified" || result.Stdout != "" {
				t.Fatal("a production read without preparation facts was executed", result)
			}
		})
	}
}

func TestPreparedShellReadSymlinksAndHardlinks(t *testing.T) {
	cwd := t.TempDir()
	first, second, link := filepath.Join(cwd, "first"), filepath.Join(cwd, "second"), filepath.Join(cwd, "ordinary")
	if err := os.WriteFile(first, []byte("first target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("second target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("first", link); err != nil {
		t.Fatal(err)
	}
	command := "cat ordinary"
	facts := prepareReadTestFacts(t, command, cwd)
	plan, _ := planShellCommand(command)
	guarded := compileShellPlanWithFacts(plan, cwd, facts)
	if result := runFactsTestCommand(t, guarded); result.ExitCode != 0 || result.Stdout != "first target\n" {
		t.Fatal("safe physical symlink target was not supported", result)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("second", link); err != nil {
		t.Fatal(err)
	}
	result := runFactsTestCommand(t, guarded)
	if payload := shellGuardResult(result, command, guarded); !shellGuardFailed(payload) || payload["code"] != "shell_path_changed" || result.Stdout != "" {
		t.Fatal("retargeted symlink retained the old approval", result)
	}
	if err := os.Link(first, filepath.Join(cwd, "hardlink")); err != nil {
		t.Fatal(err)
	}
	probe, _ := ShellReadTargetSnapshotCommand("first", cwd)
	if _, ok := shellProbeFingerprint(runFactsTestCommand(t, probe)); ok {
		t.Fatal("hardlinked read acquired preparation facts")
	}
	if err := os.Mkdir(filepath.Join(cwd, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".ssh", "id_ed25519"), []byte("controlled sensitive marker"), 0600); err != nil {
		t.Fatal(err)
	}
	probe, _ = ShellReadTargetSnapshotCommand(".ssh/id_ed25519", cwd)
	result = runFactsTestCommand(t, probe)
	if _, ok := shellProbeFingerprint(result); ok || result.Stdout != "" {
		t.Fatal("sensitive read target produced preparation data", result)
	}
}

func TestPreparedShellCompoundReadsUseEveryTarget(t *testing.T) {
	cwd := t.TempDir()
	for _, filename := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(cwd, filename), []byte(filename+" line\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	command := "cat first | head -n 1; sed -n '1p' second"
	facts := prepareReadTestFacts(t, command, cwd)
	if len(facts.Targets) != 2 {
		t.Fatal("compound read did not prepare every target")
	}
	plan, ok := planReviewShellCommandWithFacts(command, cwd, facts)
	if !ok || !plan.Guarded || plan.GuardUnavailable {
		t.Fatal("covered compound read did not preserve its bound guards")
	}
	if result := runFactsTestCommand(t, plan.DispatchCommand); result.ExitCode != 0 || !strings.Contains(result.Stdout, "first line") || !strings.Contains(result.Stdout, "second line") {
		t.Fatal("unchanged compound read failed", result)
	}
	if err := os.Rename(filepath.Join(cwd, "second"), filepath.Join(cwd, "original-second")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "second"), []byte("replacement material\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result := runFactsTestCommand(t, plan.DispatchCommand)
	if payload := shellGuardResult(result, command, plan.DispatchCommand, plan.Guarded); !shellGuardFailed(payload) || payload["code"] != "shell_path_changed" || strings.Contains(result.Stdout, "replacement material") {
		t.Fatal("a later compound node lost its prepared identity", result)
	}
	missing := facts
	missing.Targets = facts.Targets[:1]
	plan, ok = planReviewShellCommandWithFacts(command, cwd, missing)
	if !ok {
		t.Fatal("covered syntax disappeared instead of retaining the missing-fact gate")
	}
	result = runFactsTestCommand(t, plan.DispatchCommand)
	if payload := shellGuardResult(result, command, plan.DispatchCommand, plan.Guarded); !shellGuardFailed(payload) || payload["code"] != "shell_path_unverified" {
		t.Fatal("missing compound read facts were silently ignored", result)
	}
}
