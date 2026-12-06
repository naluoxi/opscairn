package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/proto/execution"
)

func TestExecutionShellExitAndCloseOutcomes(t *testing.T) {
	app := newExecutionApp(t, false)
	ctx := context.Background()
	actor, err := app.fixture.auth.ResolveSession(ctx, app.token)
	if err != nil {
		t.Fatal(err)
	}
	var host, connection idgen.ID
	if err := app.fixture.db.QueryRow("SELECT host_id FROM agents WHERE id=$1", app.fixture.agentID).Scan(&host); err != nil {
		t.Fatal(err)
	}
	if err := app.fixture.db.QueryRow("SELECT id FROM ssh_connections WHERE host_id=$1", host).Scan(&connection); err != nil {
		t.Fatal(err)
	}
	for _, transport := range []string{"ssh", "agent"} {
		t.Run(transport, func(t *testing.T) {
			if _, err := app.fixture.db.Exec("UPDATE host_grants SET agent_terminal=$3 WHERE user_id=$1 AND host_id=$2", actor.ID, host, transport == "agent"); err != nil {
				t.Fatal(err)
			}
			var conversation aichat.Conversation
			if json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &conversation) != nil {
				t.Fatal("invalid conversation")
			}
			call := func(action string, request operation.ExecutionRequest) operation.ExecutionOutcome {
				t.Helper()
				request.Description = "Verify " + action
				request.Reason = "Check the original Shell exit and close outcomes"
				raw, _ := json.Marshal(request)
				out, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, action, raw, func(view operation.ApprovalView) error {
					if view.Decision != "pending" {
						return nil
					}
					return app.execution.Decide(ctx, actor, app.token, conversation.ID, view.ID, view.Digest, true)
				})
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			request := operation.ExecutionRequest{Transport: transport, HostID: host, CWD: app.directory, Command: "pwd"}
			if transport == "ssh" {
				request.ConnectionID = connection
			}
			opened := call("execute_shell", request)
			var result struct {
				Session operation.ExecutionSessionView `json:"session"`
				Result  execution.Result               `json:"result"`
			}
			if opened.Failed || json.Unmarshal(opened.Data, &result) != nil || result.Session.ID == 0 {
				t.Fatalf("open failed: %s", opened.Data)
			}
			session := result.Session.ID
			failed := call("execute_shell", operation.ExecutionRequest{SessionID: session, Command: "printf command-error >&2; false"})
			if !failed.Failed || failed.Stop || json.Unmarshal(failed.Data, &result) != nil || result.Result.ExitCode != 1 || !result.Result.OutcomeKnown || result.Result.Stderr != "command-error" {
				t.Fatalf("nonzero exit lost its known failure: %s", failed.Data)
			}
			var status string
			if err := app.fixture.db.QueryRow("SELECT status FROM execution_operations WHERE execution_session_id=$1 ORDER BY id DESC LIMIT 1", session).Scan(&status); err != nil || status != "failed" {
				t.Fatal("command failure was recorded as success", status, err)
			}
			if next := call("execute_shell", operation.ExecutionRequest{SessionID: session, Command: "pwd"}); next.Failed || next.Stop {
				t.Fatalf("known command failure invalidated the session: %s", next.Data)
			}
			if transport == "agent" {
				app.fixture.disconnect()
				waitTerminal(t, func() bool { _, err := app.fixture.hub.ExecutionInstance(app.fixture.agentID); return err != nil })
				closed := call("close_execution_session", operation.ExecutionRequest{SessionID: session})
				if !closed.Failed || !closed.Stop || json.Unmarshal(closed.Data, &result) != nil || result.Session.State != "lost" {
					t.Fatalf("unconfirmed remote close reported success: %s", closed.Data)
				}
				if err := app.fixture.db.QueryRow("SELECT status FROM execution_operations WHERE execution_session_id=$1 ORDER BY id DESC LIMIT 1", session).Scan(&status); err != nil || status != "unknown" {
					t.Fatal("unconfirmed close was not retained as unknown", status, err)
				}
			} else if closed := call("close_execution_session", operation.ExecutionRequest{SessionID: session}); closed.Failed || closed.Stop {
				t.Fatalf("confirmed local close failed: %s", closed.Data)
			}
		})
	}
}
