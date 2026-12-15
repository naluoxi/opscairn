//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

func TestPrivateShellCapturesOnlyFD3AndDoesNotChangeCallerState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OPS_PRIVATE_TEST_STATE", "original")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := runPrivateShell(ctx, dir, "cd /; OPS_PRIVATE_TEST_STATE=changed; printf public-must-discard; printf diagnostic-must-discard >&2; printf private-capture-value >&3", nil)
	defer clear(result.artifact)
	if !result.outcomeKnown || result.exitCode != 0 || result.errorCode != "" || string(result.artifact) != "private-capture-value" {
		t.Fatal("private execution did not preserve its status and isolated descriptor")
	}
	if after, _ := os.Getwd(); after != cwd || os.Getenv("OPS_PRIVATE_TEST_STATE") != "original" {
		t.Fatal("private child changed its caller's directory or environment")
	}
}

func TestPrivateShellHasEOFAndRetainsNonzeroExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := runPrivateShell(ctx, t.TempDir(), "if read input; then exit 9; fi; printf retained >&3; exit 7", nil)
	defer clear(result.artifact)
	if !result.outcomeKnown || result.exitCode != 7 || result.errorCode != "private_execution_failed" || string(result.artifact) != "retained" {
		t.Fatal("private execution consumed control input or replaced its actual failure")
	}
}

func TestPrivateShellInjectsSecretOnlyIntoIsolatedChild(t *testing.T) {
	secret := []byte("generated-private-test-value")
	defer clear(secret)
	t.Setenv("OPSCAIRN_GENERATED_SECRET", "unrelated-agent-environment")
	result := runPrivateShell(context.Background(), t.TempDir(), `printf '%s' "$OPSCAIRN_GENERATED_SECRET" >&3`, secret)
	defer clear(result.artifact)
	if !result.outcomeKnown || result.exitCode != 0 || string(result.artifact) != string(secret) {
		t.Fatal("private child did not receive the sealed generated value")
	}
	if os.Getenv("OPSCAIRN_GENERATED_SECRET") != "unrelated-agent-environment" {
		t.Fatal("private child changed or inherited the Agent's unrelated secret")
	}
}

func TestPrivateShellDoesNotReadUserStartupFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"startup", ".profile", ".zshenv"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("printf startup >&3; exit 99\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", dir)
	t.Setenv("ZDOTDIR", dir)
	t.Setenv("ENV", filepath.Join(dir, "startup"))
	t.Setenv("BASH_ENV", filepath.Join(dir, "startup"))
	result := runPrivateShell(context.Background(), dir, "printf expected >&3", nil)
	defer clear(result.artifact)
	if !result.outcomeKnown || result.exitCode != 0 || result.errorCode != "" || string(result.artifact) != "expected" {
		t.Fatal("private execution did not run its sealed command independently of user startup files")
	}
}

func TestPrivateShellDrainsOversizedArtifactWithoutReturningPartialCredentials(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := runPrivateShell(ctx, t.TempDir(), "i=0; while [ \"$i\" -lt 17000 ]; do printf x >&3; i=$((i+1)); done", nil)
	defer clear(result.artifact)
	if !result.outcomeKnown || result.exitCode != 0 || result.errorCode != "private_output_limit" || len(result.artifact) != 0 {
		t.Fatal("artifact overflow hung execution, lost its real exit, or exposed a partial credential")
	}
}

func TestPrivateShellCancellationKillsAndWaitsForOwnedGroup(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	started := time.Now()
	result := runPrivateShell(ctx, dir, "printf initial >&3; sleep 10; printf late > must-not-exist", nil)
	defer clear(result.artifact)
	if result.outcomeKnown || result.errorCode != "private_execution_timeout" || time.Since(started) > 3*time.Second {
		t.Fatal("private cancellation did not promptly stop and reap the owned execution")
	}
	if _, err := os.Stat(filepath.Join(dir, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatal("private execution continued after confirmed process termination")
	}
}

func TestPrivateManagementReceiptRetainsOnlyBoundCiphertext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := newExecutionManager(ctx)
	defer m.close()
	request := execution.ManagementRequest{ID: "private-receipt", Kind: "private_shell", CWD: t.TempDir(), Command: "printf private-capture-value >&3"}
	jobCtx, stop := context.WithTimeout(ctx, 3*time.Second)
	receipt := &managementReceipt{session: "original-session", digest: m.managementDigest("original-session", &request), ctx: jobCtx, cancel: stop, done: make(chan struct{})}
	m.runManagement(receipt, request)
	if receipt.result.Status != "completed" || receipt.result.ExitCode != 0 || !receipt.result.OutcomeKnown || len(receipt.result.PrivateArtifact) != 0 || len(receipt.privateArtifact) == 0 {
		t.Fatal("private output was not removed from the retained ordinary result")
	}
	plain, err := m.openPrivateArtifact(receipt)
	if err != nil || string(plain) != "private-capture-value" || bytes.Contains(receipt.privateArtifact, plain) {
		clear(plain)
		t.Fatal("private artifact was not retained as authenticated ciphertext")
	}
	clear(plain)
	encoded, _ := json.Marshal(receipt.result)
	if bytes.Contains(encoded, []byte("private_artifact")) || bytes.Contains(encoded, []byte("private-capture-value")) {
		t.Fatal("ordinary receipt serialization contains private output")
	}
	receipt.session = "different-session"
	if changed, err := m.openPrivateArtifact(receipt); err == nil {
		clear(changed)
		t.Fatal("encrypted artifact was transferable to another session")
	}
	receipt.session = "original-session"
	receipt.digest[0] ^= 1
	if changed, err := m.openPrivateArtifact(receipt); err == nil {
		clear(changed)
		t.Fatal("encrypted artifact was transferable to another exact request")
	}
}

func TestPrivateManagementLifetimeUsesLeaseInsteadOfFileDeadline(t *testing.T) {
	requireManagementRoot(t)
	m, request, dir := executionFixture(t)
	request.Action, request.CWD, request.WaitMS = "manage", "", 1
	request.Management = &execution.ManagementRequest{ID: "private-lifetime", Kind: "private_shell", CWD: dir,
		Command: "printf started > '" + dir + "/started'; sleep 10", Secret: []byte("test-generated-value")}
	response := m.handle(request)
	if !response.Running || response.Management == nil {
		t.Fatal("private command was not owned independently after the first wait")
	}
	started := time.Now()
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Since(started) > time.Second {
			t.Fatal("private child did not start before lease expiry")
		}
		time.Sleep(time.Millisecond)
	}
	m.mu.Lock()
	receipt := m.management["private-lifetime"]
	_, deadline := receipt.ctx.Deadline()
	m.sessions[request.Session].touched = time.Now().Add(-11 * time.Minute)
	m.mu.Unlock()
	if deadline {
		t.Fatal("private command inherited the file management 30 second deadline")
	}
	m.maintain(time.Now())
	select {
	case <-receipt.done:
	case <-time.After(3 * time.Second):
		t.Fatal("expired controller lease left the private process running")
	}
	m.mu.Lock()
	stopped := receipt.result.Cancelled
	m.mu.Unlock()
	if !stopped {
		t.Fatal("lease cancellation did not confirm process termination")
	}
}

func TestManagementPrivateShellPreservesOriginalShellAndDecryptsOnlyReturnedCopies(t *testing.T) {
	requireManagementRoot(t)
	m, request, dir := executionFixture(t)
	shell := request
	shell.Action, shell.CWD, shell.Sequence, shell.Command = "run", "", 1, "saved=original; printf initialized"
	if response := m.handle(shell); response.Error != "" || response.Result.ExitCode != 0 {
		t.Fatal("persistent shell initialization failed")
	}
	request.Action, request.CWD = "manage", ""
	request.Management = &execution.ManagementRequest{ID: "private-copy", Kind: "private_shell", CWD: dir, Command: "saved=changed; cd /; printf x >> '" + dir + "/calls'; printf private-capture-value >&3"}
	first := m.handle(request)
	if first.Management == nil || first.Management.Status != "completed" || len(first.Management.PrivateArtifact) == 0 {
		t.Fatal("private management did not return a transient artifact")
	}
	clearManagementArtifact(first.Management)
	if len(m.management["private-copy"].result.PrivateArtifact) != 0 {
		t.Fatal("returned plaintext was stored in the management receipt")
	}
	duplicate := m.handle(request)
	if duplicate.Management == nil || string(duplicate.Management.PrivateArtifact) != "private-capture-value" {
		t.Fatal("receipt query did not produce an independent decrypted copy")
	}
	clearManagementArtifact(duplicate.Management)
	data, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(data) != "x" {
		t.Fatal("private request was replayed")
	}
	shell.Sequence, shell.Command = 2, "printf '%s' \"$saved\"; pwd -P"
	response := m.handle(shell)
	if response.Error != "" || response.Result.Stdout != "original"+dir+"\n" || response.Result.Sequence != 2 {
		t.Fatal("private execution changed original shell state or sequence")
	}
}

func TestPrivateInputIsolatedFromArtifactsAndOrdinaryOutput(t *testing.T) {
	t.Setenv("OPSCAIRN_GENERATED_SECRET", "must-not-inherit")
	t.Setenv("OPSCAIRN_USERNAME", "must-not-inherit")
	t.Setenv("OPSCAIRN_TOKEN", "must-not-inherit")
	for _, tc := range []struct {
		input   execution.PrivateInput
		command string
		exit    int
	}{
		{execution.PrivateInput{Token: "fixture-令牌"}, `test "$OPSCAIRN_TOKEN" = fixture-令牌 && test -z "$OPSCAIRN_USERNAME$OPSCAIRN_GENERATED_SECRET" || exit 8
 printf %s "$OPSCAIRN_TOKEN"; printf %s "$OPSCAIRN_TOKEN" >&2; printf %s "$OPSCAIRN_TOKEN" >&3`, 0},
		{execution.PrivateInput{Username: "fixture-user", Password: "'$(exit 2) $test"}, `test "$OPSCAIRN_USERNAME" = fixture-user && test -z "$OPSCAIRN_TOKEN$OPSCAIRN_GENERATED_SECRET" && test -n "$OPSCAIRN_PASSWORD" || exit 9
 printf %s "$OPSCAIRN_PASSWORD" >&3; exit 7`, 7},
	} {
		body, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		req := &execution.ManagementRequest{ID: "fixture", Kind: "private_input", Command: tc.command, CWD: t.TempDir(), Secret: body}
		if !managementShape(req) {
			t.Fatal("input rejected")
		}
		result := runIsolatedShell(t.Context(), req.CWD, req.Command, req.Secret, true)
		if !result.outcomeKnown || result.exitCode != tc.exit || len(result.artifact) > 0 {
			t.Fatal("wrong isolated outcome or retained private bytes")
		}
	}
}
