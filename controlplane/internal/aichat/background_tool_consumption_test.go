package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

// The encrypted operation is a stored terminal fact. These PostgreSQL tests
// exercise the actual tool boundary and notification ledger, not a remote shell.
func TestBackgroundToolConsumesCompletionBeforeFinishingTurn(t *testing.T) {
	for _, callbackFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("callback_first_%t", callbackFirst), func(t *testing.T) {
			f := newBackgroundFixture(t)
			run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Read the original execution result")
			if err != nil {
				t.Fatal(err)
			}
			view := f.completion(t)
			sealed, _ := json.Marshal(map[string]any{
				"action": "execute_shell", "request": map[string]string{"description": "Read the original result"},
				"binding": map[string]any{"transport": "agent", "resource": map[string]any{"kind": "host", "id": f.host}},
			})
			raw := consumedExecutionResult(t, view, "completed")
			if _, err := f.db.Exec("UPDATE execution_operations SET encrypted_request=$2,encrypted_result=$3 WHERE id=$1", view.ExecutionID,
				f.service.vault.Seal(fmt.Sprintf("execution-operation:%d", view.ExecutionID), sealed),
				f.service.vault.Seal(fmt.Sprintf("execution-result:%d", view.ExecutionID), raw)); err != nil {
				t.Fatal(err)
			}
			if callbackFirst {
				f.service.executionCompleted(f.actor, f.token, f.conversation, view)
			}
			args, _ := json.Marshal(map[string]any{"execution_id": view.ExecutionID})
			outcome, err := run.executeTool(aitools.Call{ID: "consume-original", Name: "execution_get_output", Arguments: args}, func(event Event) error {
				if event.Tool != nil && event.Tool.Status == "completed" {
					// Consumption is committed before exposing the finished tool,
					// even if a later tool in this turn will wait another five minutes.
					assertConsumedExecution(t, f, view.ExecutionID, run.turn.ID)
				}
				return nil
			})
			if err != nil || outcome.Failed {
				t.Fatalf("actual output tool failed: outcome=%s error=%v", outcome.Data, err)
			}
			assertConsumedExecution(t, f, view.ExecutionID, run.turn.ID)
			if !callbackFirst {
				f.service.executionCompleted(f.actor, f.token, f.conversation, view)
			}
			finishConsumptionUserTurn(t, f, run)
			f.waitIdle(t)
			if f.calls.Load() != 1 {
				t.Fatalf("consumed tool result also woke a completion turn: %d requests", f.calls.Load())
			}
		})
	}
}
