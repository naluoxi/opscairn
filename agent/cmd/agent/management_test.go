//go:build linux || darwin

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/shellsession"
	"github.com/naluoxi/opscairn/proto/execution"
)

func requireManagementRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("native manager positive tests require the actual root account")
	}
}

func TestManagementRootAdmissionCannotBeOverridden(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("negative root admission requires an unprivileged account")
	}
	m, request, dir := executionFixture(t)
	request.Action, request.CWD = "manage", ""
	request.Management = &execution.ManagementRequest{ID: "root-check", Kind: "file_read", File: &execution.FileRequest{Path: filepath.Join(dir, "ordinary")}}
	response := m.handle(request)
	if response.Management == nil || response.Management.ErrorCode != "management_root_required" || !response.Management.OutcomeKnown || len(m.management) != 0 {
		t.Fatalf("unprivileged management entered execution: %+v", response)
	}
}

func TestManagementEditReceiptDoesNotReplayOrChangeShellSequence(t *testing.T) {
	requireManagementRoot(t)
	m, request, dir := executionFixture(t)
	filename := filepath.Join(dir, "ordinary")
	if err := os.WriteFile(filename, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	request.Action, request.CWD = "manage", ""
	request.Management = &execution.ManagementRequest{ID: "read-file", Kind: "file_read", File: &execution.FileRequest{Path: filename}}
	read := m.handle(request)
	if read.Management == nil || !read.Management.OutcomeKnown || read.Management.Status != "completed" || read.Management.File == nil {
		t.Fatalf("native read failed: %+v", read)
	}
	request.Management = &execution.ManagementRequest{ID: "edit-file", Kind: "file_edit", File: &execution.FileRequest{Path: filename, Expected: read.Management.File, Content: "updated\n"}}
	first := m.handle(request)
	if first.Management == nil || !first.Management.OutcomeKnown || first.Management.Status != "completed" {
		t.Fatalf("native edit failed: %+v", first)
	}
	if err := os.WriteFile(filename, []byte("external\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if duplicate := m.handle(request); duplicate.Management == nil || duplicate.Management.Status != "completed" {
		t.Fatalf("completed native request was not a receipt lookup: %+v", duplicate)
	}
	changed := *request.Management.File
	changed.Content = "must-not-publish\n"
	request.Management = &execution.ManagementRequest{ID: "edit-file", Kind: "file_edit", File: &changed}
	if response := m.handle(request); response.Management == nil || response.Management.ErrorCode != "management_request_changed" {
		t.Fatalf("changed parameters under the same native ID were accepted: %+v", response)
	}
	data, err := os.ReadFile(filename)
	if err != nil || string(data) != "external\n" {
		t.Fatal("native request was replayed or changed after completion")
	}
	request.Action, request.Management = "manage_result", &execution.ManagementRequest{ID: "edit-file"}
	if response := m.handle(request); response.Management == nil || response.Management.File == nil || response.Management.File.Hash != first.Management.File.Hash {
		t.Fatalf("receipt retrieval lost the original native result: %+v", response)
	}
	request.Action, request.Management, request.Command, request.Sequence = "run", nil, "printf shell-preserved", 1
	if response := m.handle(request); response.Error != "" || response.Result.Stdout != "shell-preserved" || response.Result.Sequence != 1 || response.Result.CWD != dir {
		t.Fatalf("native execution changed shell sequence or working directory: %+v", response)
	}
}

func TestManagementAndShellCannotOverlapWithinOriginalSession(t *testing.T) {
	requireManagementRoot(t)
	m, request, dir := executionFixture(t)
	shell := request
	shell.Action, shell.CWD, shell.Sequence, shell.ExecutionID, shell.WaitMS = "run", "", 1, "shell-job", 1
	shell.Command = "sleep 0.2; printf complete"
	if response := m.handle(shell); !response.Running {
		t.Fatalf("shell background job did not start: %+v", response)
	}
	request.Action, request.CWD = "manage", ""
	request.Management = &execution.ManagementRequest{ID: "native-during-shell", Kind: "file_read", File: &execution.FileRequest{Path: filepath.Join(dir, "ordinary")}}
	if response := m.handle(request); response.Management == nil || response.Management.ErrorCode != "management_session_busy" {
		t.Fatalf("native operation overlapped an existing shell job: %+v", response)
	}
	_ = executionResult(t, m, shell)
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	receipt := &managementReceipt{session: request.Session, ctx: ctx, cancel: cancel, done: make(chan struct{}), result: execution.ManagementResponse{ID: "native-running", Status: "running"}}
	m.mu.Lock()
	m.sessions[request.Session].management = receipt
	m.management["native-running"] = receipt
	m.mu.Unlock()
	shell.Sequence, shell.ExecutionID = 2, "shell-during-native"
	if response := m.handle(shell); response.Error != shellsession.ErrBusy.Error() {
		t.Fatalf("shell execution overlapped an existing native job: %+v", response)
	}
	cancel()
	request.Action, request.Management = "manage_result", &execution.ManagementRequest{ID: "native-running"}
	response := m.handle(request)
	if !response.Running || response.Management == nil || response.Management.OutcomeKnown || response.Management.ErrorCode != "management_deadline_exceeded" {
		t.Fatalf("unfinished native work was released as a confirmed timeout: %+v", response)
	}
	if response := m.handle(shell); response.Error != shellsession.ErrBusy.Error() {
		t.Fatal("native timeout released the session before actual work finished")
	}
	m.mu.Lock()
	receipt.result.Status, receipt.result.OutcomeKnown = "completed", true
	close(receipt.done)
	m.mu.Unlock()
	if response := m.handle(shell); response.Error != "" && !response.Running {
		t.Fatalf("completed native receipt permanently blocked shell execution: %+v", response)
	}
}

func TestManagementDigestBindsPrivateRequestsToProcessAndSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, second := newExecutionManager(ctx), newExecutionManager(ctx)
	defer first.close()
	defer second.close()
	request := &execution.ManagementRequest{ID: "secret-operation", Kind: "private_shell", CWD: "/tmp", Command: "generate-and-capture"}
	digest := first.managementDigest("original-session", request)
	if len(digest) != 32 || string(digest) == string(second.managementDigest("original-session", request)) || string(digest) == string(first.managementDigest("other-session", request)) {
		t.Fatal("native request identity was not privately bound to this process and session")
	}
	request.Command = "changed-command"
	if string(digest) == string(first.managementDigest("original-session", request)) {
		t.Fatal("changed secret input retained the original request identity")
	}
	if execution.ManagementTimeoutMS != int((30*time.Second)/time.Millisecond) {
		t.Fatal("native execution budget changed")
	}
}
