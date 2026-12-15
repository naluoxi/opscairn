//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/shellsession"
	"github.com/naluoxi/opscairn/proto/execution"
)

func TestExecutionRequestEscapedPrivateInputs(t *testing.T) {
	field := strings.Repeat("&", execution.MaxPrivateFieldBytes)
	for _, tc := range []struct {
		name    string
		input   execution.PrivateInput
		command string
	}{
		{"token", execution.PrivateInput{Token: field}, "true"},
		{"account", execution.PrivateInput{Username: field, Password: field}, strings.Repeat("<", shellsession.MaxCommandBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			request := execution.Request{
				Action: "manage", Instance: strings.Repeat("1", 48), Session: strings.Repeat("2", 32), WaitMS: 1,
				Management: &execution.ManagementRequest{
					ID: "42", Kind: "private_input", CWD: "/tmp", Command: tc.command, Secret: secret,
				},
			}
			var wire bytes.Buffer
			if err := json.NewEncoder(&wire).Encode(request); err != nil {
				t.Fatal(err)
			}
			size := wire.Len()
			var got execution.Request
			if err := decodeExecutionRequest(&wire, &got); err != nil {
				t.Fatalf("decode %d-byte request: %v", size, err)
			}
			if !managementShape(got.Management) || got.Management.Command != tc.command || !bytes.Equal(got.Management.Secret, secret) {
				t.Fatal("private input or command changed in transit")
			}
		})
	}
}

func TestExecutionRequestRejectsOversizedAndUnknownFields(t *testing.T) {
	for _, raw := range []string{
		`{"command":"` + strings.Repeat("x", maxExecutionRequestBytes) + `"}`,
		`{"unexpected":true}`,
	} {
		if decodeExecutionRequest(strings.NewReader(raw), &execution.Request{}) == nil {
			t.Fatal("invalid execution request accepted")
		}
	}
}

func executionFixture(t *testing.T) (*executionManager, execution.Request, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := newExecutionManager(ctx)
	t.Cleanup(func() {
		cancel()
		m.close()
	})
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := execution.Request{Instance: m.instance, Session: strings.Repeat("1", 32), CWD: dir, Action: "open"}
	if response := m.handle(request); response.Error != "" || !response.Result.StatePreserved {
		t.Fatalf("open: %+v", response)
	}
	return m, request, dir
}

func executionResult(t *testing.T, m *executionManager, request execution.Request) execution.Response {
	t.Helper()
	request.Action, request.WaitMS = "result", 25
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		response := m.handle(request)
		if !response.Running {
			return response
		}
	}
	t.Fatal("execution did not finish within test budget")
	return execution.Response{}
}

func executionPartial(t *testing.T, m *executionManager, request execution.Request, stderr string) execution.Response {
	t.Helper()
	request.Action, request.WaitMS = "result", 5
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		response := m.handle(request)
		if response.Running && strings.Contains(response.Result.Stdout, "ready") && strings.Contains(response.Result.Stderr, stderr) {
			return response
		}
		if !response.Running || response.Error != "" {
			t.Fatalf("expected running output snapshot: %+v", response)
		}
	}
	t.Fatal("partial output was not observable")
	return execution.Response{}
}

func TestExecutionBackgroundIdentityAndNoReplay(t *testing.T) {
	m, request, dir := executionFixture(t)
	request.Action, request.ExecutionID, request.Sequence, request.WaitMS = "run", "operation-1", 1, 1
	request.Command = "printf x >> calls; printf ready; printf diagnostic >&2; sleep 0.5; printf done"
	first := m.handle(request)
	if !first.Running || first.Error != "" || first.ExecutionID != request.ExecutionID || first.Result.Sequence != 1 || first.Result.OutcomeKnown {
		t.Fatalf("short wait killed or lost accepted job: %+v", first)
	}
	partial := executionPartial(t, m, request, "diagnostic")
	if partial.ExecutionID != first.ExecutionID || partial.Result.OutcomeKnown || !strings.Contains(partial.Result.Stderr, "diagnostic") {
		t.Fatalf("partial output identity lost: %+v", partial)
	}
	if duplicate := m.handle(request); !duplicate.Running || duplicate.ExecutionID != first.ExecutionID {
		t.Fatalf("duplicate run was not a lookup: %+v", duplicate)
	}
	changed := request
	changed.Command = "touch must-not-exist"
	if response := m.handle(changed); response.Error != shellsession.ErrOrder.Error() {
		t.Fatalf("changed content under same ID accepted: %+v", response)
	}
	changed = request
	changed.ExecutionID, changed.Sequence = "operation-2", 2
	if response := m.handle(changed); response.Error != shellsession.ErrBusy.Error() || response.Running {
		t.Fatalf("a second command entered the busy shell: %+v", response)
	}
	completed := executionResult(t, m, request)
	if completed.Error != "" || completed.ExecutionID != first.ExecutionID || completed.Result.Stdout != "readydone" || !completed.Result.OutcomeKnown || !completed.Result.StatePreserved {
		t.Fatalf("background job did not complete: %+v", completed)
	}
	if replay := m.handle(request); replay.Running || replay.Error != "" || replay.Result.Stdout != completed.Result.Stdout {
		t.Fatalf("completed duplicate did not return cached result: %+v", replay)
	}
	data, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(data) != "x" {
		t.Fatalf("command was replayed: %q (%v)", data, err)
	}
	request.ExecutionID, request.Sequence, request.Command, request.WaitMS = "operation-2", 2, "false", 0
	if response := m.handle(request); response.Error != "" || !response.Result.OutcomeKnown || response.Result.ExitCode != 1 || !response.Result.StatePreserved {
		t.Fatalf("ordinary command failure lost the shell: %+v", response)
	}
	request.ExecutionID, request.Sequence, request.Command = "operation-3", 3, "pwd"
	if response := m.handle(request); response.Error != "" || response.Result.ExitCode != 0 || !response.Result.StatePreserved {
		t.Fatalf("next command after a known failure was blocked: %+v", response)
	}
}

func TestExecutionCancelRequiresExactIdentityAndConfirmsExit(t *testing.T) {
	m, request, dir := executionFixture(t)
	request.Action, request.ExecutionID, request.Sequence, request.WaitMS = "run", "cancel-job", 1, 1
	request.Command = "printf ready; sleep 20; touch must-not-exist"
	if response := m.handle(request); !response.Running {
		t.Fatalf("job did not start: %+v", response)
	}
	executionPartial(t, m, request, "")
	cancel := request
	cancel.Action, cancel.ExecutionID, cancel.WaitMS = "cancel", "different-job", 1000
	if response := m.handle(cancel); response.Error == "" || response.Cancelled {
		t.Fatalf("wrong ID cancelled the command: %+v", response)
	}
	cancel.ExecutionID, cancel.Sequence = request.ExecutionID, 2
	if response := m.handle(cancel); response.Error == "" || response.Cancelled {
		t.Fatalf("wrong sequence cancelled the command: %+v", response)
	}
	cancel.Sequence = 1
	response := m.handle(cancel)
	if !response.Cancelled || response.Running || response.Result.StatePreserved || response.ExecutionID != request.ExecutionID || response.Result.OutcomeKnown {
		t.Fatalf("cancellation was not confirmed accurately: %+v", response)
	}
	response = executionResult(t, m, request)
	if !response.Cancelled || response.Result.StatePreserved {
		t.Fatalf("cancellation confirmation was not retained: %+v", response)
	}
	if _, err := os.Stat(filepath.Join(dir, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatal("command continued after confirmed cancellation")
	}
	request.ExecutionID, request.Sequence, request.Command = "after-cancel", 2, "touch must-not-exist"
	if response := m.handle(request); response.Error == "" || response.Running {
		t.Fatalf("cancelled shell was silently recreated: %+v", response)
	}
}

func TestExecutionControllerLeaseAndLegacyRequests(t *testing.T) {
	for _, renew := range []bool{false, true} {
		t.Run(map[bool]string{false: "expired", true: "renewed"}[renew], func(t *testing.T) {
			m, request, _ := executionFixture(t)
			request.Action, request.Sequence, request.WaitMS = "run", 1, 1
			request.Command = "printf ready; sleep 0.5; printf done"
			response := m.handle(request)
			if !response.Running || response.ExecutionID != request.Session+":1" {
				t.Fatalf("legacy request did not get a stable ID: %+v", response)
			}
			executionPartial(t, m, request, "")
			m.mu.Lock()
			m.sessions[request.Session].touched = time.Now().Add(-11 * time.Minute)
			m.mu.Unlock()
			if renew {
				poll := request
				poll.Action, poll.WaitMS = "result", 0
				if response := m.handle(poll); !response.Running || response.Error != "" {
					t.Fatalf("valid controller poll failed to renew job: %+v", response)
				}
			}
			m.maintain(time.Now())
			response = executionResult(t, m, request)
			if renew {
				if response.Error != "" || !response.Result.OutcomeKnown || !response.Result.StatePreserved {
					t.Fatalf("renewed running job was expired: %+v", response)
				}
			} else if response.Result.OutcomeKnown || response.Result.StatePreserved || response.Error == "" {
				t.Fatalf("lost controller lease left active shell alive or invented completion: %+v", response)
			}
		})
	}
}

func TestExecutionWaitAndIDValidation(t *testing.T) {
	m, request, _ := executionFixture(t)
	request.Action, request.ExecutionID, request.Sequence, request.Command = "run", "bounded-job", 1, "printf complete"
	for _, test := range []struct {
		waitMS int
		id     string
	}{
		{-1, request.ExecutionID},
		{execution.DefaultWaitMS + 1, request.ExecutionID},
		{0, strings.Repeat("x", 129)},
		{0, "x\x00y"},
	} {
		invalid := request
		invalid.WaitMS, invalid.ExecutionID = test.waitMS, test.id
		if response := m.handle(invalid); response.Error != shellsession.ErrInvalid.Error() || response.Running {
			t.Fatalf("invalid request started execution: %+v", response)
		}
	}
	if execution.DefaultWaitMS != 300000 {
		t.Fatal("production default wait threshold changed")
	}
	if response := m.handle(request); response.Error != "" || !response.Result.OutcomeKnown || response.Result.Stdout != "complete" {
		t.Fatalf("default wait or validation consumed the sequence: %+v", response)
	}
}
