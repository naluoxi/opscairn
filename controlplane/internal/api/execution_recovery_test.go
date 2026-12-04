package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionOperationRecoversRetainedResultWithoutReplay(t *testing.T) {
	app := newExecutionApp(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	actor, err := app.fixture.auth.ResolveSession(ctx, app.token)
	if err != nil {
		t.Fatal(err)
	}
	var conversation aichat.Conversation
	if err := json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &conversation); err != nil {
		t.Fatal(err)
	}
	if err := app.execution.SetMode(ctx, actor, app.token, conversation.ID, operation.ApproveForMe, false); err != nil {
		t.Fatal(err)
	}
	// The real Agent is bound by the enrolled resource, not its self-reported name.
	var host idgen.ID
	if err := app.fixture.db.QueryRow("SELECT host_id FROM agents WHERE id=$1", app.fixture.agentID).Scan(&host); err != nil {
		t.Fatal(err)
	}
	approve := func(view operation.ApprovalView) error {
		if view.Decision != "pending" {
			return nil
		}
		return app.execution.Decide(ctx, actor, app.token, conversation.ID, view.ID, view.Digest, true)
	}
	// API execution stays inside the enabled fixed-output subset. The native
	// Agent protocol test separately retains variables and a non-idempotent file
	// counter across a TCP interruption without claiming D102 state binding.
	request := operation.ExecutionRequest{Transport: "agent", HostID: host, CWD: app.directory, Command: "printf ready; sleep 2; printf recovered", Description: "Verify retained Shell execution", Reason: "Check the original result and state without replaying the command"}
	raw, _ := json.Marshal(request)
	finished := make(chan operation.ExecutionOutcome, 1)
	failed := make(chan error, 1)
	go func(original json.RawMessage) {
		outcome, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", original, approve)
		finished <- outcome
		failed <- err
	}(raw)
	var session idgen.ID
	waitTerminal(t, func() bool {
		views, err := app.execution.ExecutionProgress(ctx, actor, app.token, conversation.ID)
		if err == nil && len(views) == 1 && strings.Contains(string(views[0].Result), "ready") {
			session = views[0].SessionID
			return session != 0
		}
		return false
	})
	app.fixture.dropTransport()
	statusRequest, _ := json.Marshal(operation.ExecutionRequest{SessionID: session})
	deadline := time.Now().Add(2 * time.Second)
	for {
		status, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "get_execution_status", statusRequest, nil)
		var snapshot struct {
			Status string `json:"status"`
		}
		if err == nil && json.Unmarshal(status.Data, &snapshot) == nil && snapshot.Status == "unknown" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("disconnect did not expose the original uncertain execution: %s %v", status.Data, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	request = operation.ExecutionRequest{SessionID: session, Command: "pwd", Description: request.Description, Reason: request.Reason}
	raw, _ = json.Marshal(request)
	if _, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", raw, approve); err == nil {
		t.Fatal("unknown session advanced before original result reconciliation")
	}
	// The owned worker keeps querying the original ID while this waiter stays
	// attached. A transport interruption need not end the tool with unknown if
	// the exact retained result becomes available before its wait expires.
	recovered, err := <-finished, <-failed
	if err != nil || recovered.Stop || recovered.Failed || !strings.Contains(string(recovered.Data), "recovered") {
		t.Fatalf("original worker did not recover its retained result: %s %v", recovered.Data, err)
	}
	waitTerminal(t, func() bool {
		_, err := app.fixture.hub.ExecutionInstance(app.fixture.agentID)
		return err == nil
	})
	raw, _ = json.Marshal(operation.ExecutionRequest{SessionID: session})
	deadline = time.Now().Add(10 * time.Second)
	var result operation.ExecutionOutcome
	for {
		result, err = app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "get_execution_status", raw, nil)
		if err == nil && !result.Failed && strings.Contains(string(result.Data), "recovered") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retained result was not recovered: %s %v", result.Data, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	request.Command = "pwd"
	raw, _ = json.Marshal(request)
	result, err = app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", raw, approve)
	if err != nil || result.Failed || !strings.Contains(string(result.Data), app.directory) {
		t.Fatalf("reconciled session could not continue: %s %v", result.Data, err)
	}
	var dispatches int
	if err := app.fixture.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='execution.dispatched' AND target IN
(SELECT id::text FROM execution_operations WHERE conversation_id=$1 AND action='execute_shell' AND encrypted_result IS NOT NULL)`, conversation.ID).Scan(&dispatches); err != nil || dispatches != 2 {
		t.Fatal("original operation was dispatched more than once", dispatches, err)
	}
}
