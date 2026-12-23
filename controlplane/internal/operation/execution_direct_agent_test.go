package operation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

// Only the authenticated Agent wire is simulated. The dispatcher, ACLs,
// sessions, cancellation, audit and encrypted receipts use the real service.
type directAgent struct {
	mu      sync.Mutex
	started chan struct{}
	runs    int
	content string
}

func (*directAgent) ExecutionProfile(string) (string, string, error)    { return "process", "bash", nil }
func (*directAgent) BackgroundExecutionInstance(string) (string, error) { return "process", nil }
func (*directAgent) ManagementExecutionInstance(string) (string, error) { return "process", nil }
func (*directAgent) PrivateInputInstance(string) (string, error) {
	panic("private input is unavailable")
}
func (*directAgent) Updating(string) bool { return false }
func (a *directAgent) ExchangeExecution(ctx context.Context, agent string, r execution.Request) (execution.Response, error) {
	if agent != "fixture-agent" || r.Instance != "process" || r.Session == "" {
		return execution.Response{}, agentapi.ErrExecutionInstance
	}
	result := execution.Result{Sequence: r.Sequence, OutcomeKnown: true, StatePreserved: true, CWD: r.CWD}
	switch r.Action {
	case "open", "close":
	case "run":
		a.mu.Lock()
		a.runs++
		a.mu.Unlock()
		switch r.Command {
		case "block":
			return execution.Response{Result: execution.Result{Sequence: r.Sequence, Stdout: "partial"}, Running: true}, nil
		case "lost":
			return execution.Response{}, agentapi.ErrExecutionInstance
		default:
			result.Stdout = r.Command
			result.CWD = "/tmp/next"
		}
	case "result":
		if a.started != nil {
			close(a.started)
			<-ctx.Done()
			return execution.Response{}, ctx.Err()
		}
		result.Stdout = "retained"
	case "cancel":
		return execution.Response{Cancelled: true, Result: result}, nil
	case "manage":
		a.mu.Lock()
		defer a.mu.Unlock()
		file := r.Management.File
		response := &execution.ManagementResponse{ID: r.Management.ID, Status: "completed", OutcomeKnown: true}
		if r.Management.Kind == "file_edit" {
			if file.Expected.Content != a.content {
				response.Status, response.ErrorCode = "failed", "file_changed"
				return execution.Response{Management: response}, nil
			}
			a.content = file.Content
		}
		response.File = &execution.FileSnapshot{Path: file.Path, Exists: true, Identity: "file", ParentPath: "/tmp", ParentIdentity: "directory", Content: a.content, Size: int64(len(a.content)), Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(a.content)))}
		return execution.Response{Management: response}, nil
	default:
		return execution.Response{}, agentapi.ErrExecutionUnsupported
	}
	return execution.Response{Result: result}, nil
}

func TestDirectAgentFilesAndScope(t *testing.T) {
	f := newDirectFixture(t)
	h := &directAgent{content: "port=8080\r\n"}
	f.s.hub = h
	data := f.execute(t, "list_execution_targets", ExecutionRequest{HostID: 7})
	if !strings.Contains(string(data), "fixture-agent") {
		t.Fatalf("missing Agent %s", data)
	}
	data = f.execute(t, "read_file", ExecutionRequest{HostID: 7, CWD: "/tmp", Path: "/tmp/test"})
	session := directSession(t, data)
	var read struct {
		Snapshot idgen.ID `json:"snapshot_id"`
	}
	if json.Unmarshal(data, &read) != nil || read.Snapshot <= 0 || strings.Contains(string(data), "file_snapshot") {
		t.Fatalf("invalid projected file receipt %s", data)
	}
	f.refused(t, f.next(), "execute_shell", ExecutionRequest{SessionID: session, Command: "pwd"})
	old, next := "8080", "8181"
	edit := ExecutionRequest{SessionID: session, SnapshotID: read.Snapshot, OldString: &old, NewString: &next}
	readOnly := f.next()
	readOnly.Check = func(ctx context.Context, scope string, target ResourceRef) error {
		if scope != "files.read" {
			return authz.ErrDenied
		}
		return f.call.Check(ctx, scope, target)
	}
	f.refused(t, readOnly, "edit_file", edit)
	data = f.execute(t, "edit_file", edit)
	if !strings.Contains(string(data), `"changed":true`) || strings.Contains(string(data), `"file_snapshot"`) {
		t.Fatalf("edit receipt %s", data)
	}
	var written struct {
		ID idgen.ID `json:"execution_id"`
	}
	if json.Unmarshal(data, &written) != nil || written.ID <= 0 {
		t.Fatal("missing file execution id")
	}
	f.refused(t, readOnly, "get_execution_output", ExecutionRequest{ExecutionID: written.ID})
	f.execute(t, "get_execution_output", ExecutionRequest{ExecutionID: written.ID})
	out, err := f.s.ExecuteDirect(t.Context(), f.next(), "edit_file", mustDirectJSON(t, edit))
	if err != nil || !out.Failed || out.Stop || !strings.Contains(string(out.Data), "file_changed") {
		t.Fatalf("stale edit was not rejected %s %v", out.Data, err)
	}
	f.execute(t, "close_execution_session", ExecutionRequest{SessionID: session})
	shell := f.execute(t, "execute_shell", ExecutionRequest{HostID: 7, CWD: "/tmp", Transport: "agent", Command: "cd /tmp/next"})
	shellSession := directSession(t, shell)
	f.refused(t, f.next(), "read_file", ExecutionRequest{SessionID: shellSession, Path: "/tmp/test"})
	data = f.execute(t, "get_execution_status", ExecutionRequest{SessionID: shellSession})
	if !strings.Contains(string(data), "/tmp/next") {
		t.Fatalf("lost shell state %s", data)
	}
	f.execute(t, "close_execution_session", ExecutionRequest{SessionID: shellSession})
}

func mustDirectJSON(t *testing.T, r ExecutionRequest) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDirectAgentBackgroundAndCancellation(t *testing.T) {
	f := newDirectFixture(t)
	h := &directAgent{started: make(chan struct{})}
	f.s.hub = h
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	command := mustDirectJSON(t, ExecutionRequest{HostID: 7, CWD: "/tmp", Transport: "agent", Command: "block"})
	call := f.next()
	done := make(chan error, 1)
	go func() { _, err := f.s.ExecuteDirect(ctx, call, "execute_shell", command); done <- err }()
	select {
	case <-h.started:
	case err := <-done:
		t.Fatal("command not started", err)
	case <-time.After(10 * time.Second):
		t.Fatal("background command timed out")
	}
	disconnect()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var list struct {
		Executions []BackgroundExecutionSummary `json:"executions"`
	}
	data := f.execute(t, "list_background_executions", ExecutionRequest{})
	if json.Unmarshal(data, &list) != nil || len(list.Executions) != 1 || list.Executions[0].ExecutionID != call.CallID {
		t.Fatalf("detached job disappeared %s", data)
	}
	session := list.Executions[0].SessionID
	data = f.execute(t, "get_execution_status", ExecutionRequest{SessionID: session})
	if !strings.Contains(string(data), "partial") {
		t.Fatalf("no current output %s", data)
	}
	f.refused(t, f.next(), "close_execution_session", ExecutionRequest{SessionID: session})
	wrong := f.next()
	wrong.WorkID++
	r := ExecutionRequest{ExecutionID: call.CallID}
	f.refused(t, wrong, "get_execution_output", r)
	f.refused(t, wrong, "cancel_execution", r)
	denied := f.next()
	denied.Check = func(context.Context, string, ResourceRef) error { return authz.ErrDenied }
	f.refused(t, denied, "get_execution_status", ExecutionRequest{SessionID: session})
	f.refused(t, denied, "get_execution_output", r)
	f.refused(t, denied, "cancel_execution", r)
	f.refused(t, denied, "list_background_executions", ExecutionRequest{})
	if _, err := f.s.ExecuteDirect(t.Context(), f.next(), "cancel_execution", mustDirectJSON(t, r)); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.ExecuteDirect(t.Context(), f.next(), "get_execution_output", mustDirectJSON(t, r))
	if err != nil || !out.Failed || out.Stop || !strings.Contains(string(out.Data), `"cancelled":true`) {
		t.Fatalf("original cancellation %s %v", out.Data, err)
	}
	f.s.mu.Lock()
	pending := len(f.s.pendingCompletions)
	f.s.mu.Unlock()
	if pending != 0 {
		t.Fatal("direct completion queued an AI resume")
	}
	f.revoked.Store(true)
	f.refused(t, f.next(), "get_execution_output", r)
}

func TestDirectAgentLostReceiptNoRetry(t *testing.T) {
	f := newDirectFixture(t)
	h := &directAgent{}
	f.s.hub = h
	call := f.next()
	r := ExecutionRequest{HostID: 7, CWD: "/tmp", Transport: "agent", Command: "lost"}
	out, err := f.s.ExecuteDirect(t.Context(), call, "execute_shell", mustDirectJSON(t, r))
	if err != nil || !out.Stop || !out.Failed {
		t.Fatalf("unknown outcome %s %v", out.Data, err)
	}
	f.refused(t, f.next(), "execute_shell", r)
	data := f.execute(t, "get_execution_output", ExecutionRequest{ExecutionID: call.CallID})
	if !strings.Contains(string(data), "retained") {
		t.Fatalf("missing receipt %s", data)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs != 1 {
		t.Fatalf("replayed %d commands", h.runs)
	}
}

func TestDirectGrantRevokedDuringShell(t *testing.T) {
	f := newDirectFixture(t)
	h := &directAgent{started: make(chan struct{})}
	f.s.hub = h
	call := f.next()
	command := mustDirectJSON(t, ExecutionRequest{HostID: 7, CWD: "/tmp", Transport: "agent", Command: "block"})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		out, err := f.s.ExecuteDirect(ctx, call, "execute_shell", command)
		if out.Data != nil {
			err = errors.New("revoked result was delivered")
		}
		done <- err
	}()
	select {
	case <-h.started:
	case err := <-done:
		t.Fatal("command not started", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	f.revoked.Store(true)
	if err := <-done; !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("revocation did not suppress the result: %v", err)
	}
	var status string
	if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=$1", call.CallID).Scan(&status); err != nil || status != "cancelled" {
		t.Fatal("revoked command did not cancel", status, err)
	}
}
