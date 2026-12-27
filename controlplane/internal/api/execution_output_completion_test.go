package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// The provider is deterministic; PostgreSQL, the API, mTLS Agent, original Shell
// process, completion callback and notification consumer are real. No vendor
// model behavior or five-minute wall-clock duration is claimed by this test.
func TestExecutionRealAgentOutputWaitConsumesCompletionOnce(t *testing.T) {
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
	command := "printf started; sleep 3; printf finished"
	runArgs, _ := json.Marshal(operation.ExecutionRequest{
		Transport: "agent", HostID: host, CWD: app.directory, Command: command,
		Description: "Wait for the original isolated command", Reason: "Verify completion is consumed exactly once",
	})
	waitCtx, stopWaiting := context.WithCancel(ctx)
	defer stopWaiting()
	started := make(chan error, 1)
	go func() {
		_, err := app.execution.Execute(waitCtx, actor, app.token, conversation.ID, 0, "execute_shell", runArgs, approve)
		started <- err
	}()
	waitTerminal(t, func() bool {
		views, err := app.execution.ExecutionProgress(ctx, actor, app.token, conversation.ID)
		return err == nil && len(views) == 1 && strings.Contains(string(views[0].Result), "started")
	})
	// Detaching the initial waiter is an existing production lifecycle path.
	// It leaves this exact process owned by the runtime without a test setting
	// that changes the production five-minute wait threshold.
	stopWaiting()
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatalf("initial waiter did not detach from the running command: %v", err)
	}
	var executionID idgen.ID
	if err := app.fixture.db.QueryRow("SELECT id FROM execution_operations WHERE conversation_id=$1 AND action='execute_shell' AND status='running'", conversation.ID).Scan(&executionID); err != nil {
		t.Fatal("original owned execution was not still running", err)
	}
	var providerCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := providerCalls.Add(1)
		var output []any
		if call == 1 {
			args, _ := json.Marshal(map[string]any{"execution_id": executionID})
			output = []any{map[string]any{"type": "function_call", "call_id": "wait-original", "name": "execution_get_output", "arguments": string(args)}}
		} else {
			output = []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "The original execution finished."}}}}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		encoded, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": output}})
		fmt.Fprintf(w, "data: %s\n\n", encoded)
	}))
	defer provider.Close()
	if _, err := app.fixture.db.Exec("UPDATE ai_models SET base_url=$2 WHERE id=$1", app.model, provider.URL+"/v1"); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/ai/conversations/%d", conversation.ID)
	body, _ := json.Marshal(map[string]string{"content": "Wait for and read the original execution result."})
	request, _ := http.NewRequestWithContext(ctx, "POST", app.server.URL+base+"/messages", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: app.token})
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("output-reader turn admission", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	var turn *aichat.Turn
	var readStarted time.Time
	consumed := false
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var event aichat.Event
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &event); err != nil {
			t.Fatal(err)
		}
		if event.Tool != nil && event.Tool.Name == "execution_get_output" {
			if event.Tool.Status == "running" {
				readStarted = time.Now()
			} else if event.Tool.Status == "completed" {
				var status string
				if err := app.fixture.db.QueryRow("SELECT status FROM ai_execution_notifications WHERE execution_id=$1", executionID).Scan(&status); err != nil || status != "delivered" {
					t.Fatal("tool finish was visible before completion consumption", status, err)
				}
				var result struct {
					Status string `json:"status"`
				}
				if json.Unmarshal(event.Tool.Result, &result) != nil || result.Status != "completed" || readStarted.IsZero() || time.Since(readStarted) < time.Second {
					t.Fatalf("output tool did not block until the real command finished: %s", event.Tool.Result)
				}
				consumed = true
			}
		}
		if event.Type == "done" {
			turn = event.Turn
		}
	}
	if scanner.Err() != nil || turn == nil || turn.Status != "completed" || !consumed {
		t.Fatalf("output-reader turn failed: %+v consumed=%t error=%v", turn, consumed, scanner.Err())
	}
	// A completion callback racing the tool consumer must not create another
	// turn or send an additional provider request after the original turn ends.
	quiet := time.NewTimer(time.Second)
	defer quiet.Stop()
	<-quiet.C
	var turns, operations int
	if err := app.fixture.db.QueryRow("SELECT count(*) FROM ai_turns WHERE conversation_id=$1", conversation.ID).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if err := app.fixture.db.QueryRow("SELECT count(*) FROM execution_operations WHERE conversation_id=$1 AND action='execute_shell'", conversation.ID).Scan(&operations); err != nil {
		t.Fatal(err)
	}
	if turns != 1 || operations != 1 || providerCalls.Load() != 2 {
		t.Fatalf("one completion was consumed twice: turns=%d operations=%d provider_requests=%d", turns, operations, providerCalls.Load())
	}
	var dispatches int
	if err := app.fixture.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='execution.dispatched' AND target=$1", fmt.Sprint(executionID)).Scan(&dispatches); err != nil || dispatches != 1 {
		t.Fatal("the original Shell operation was dispatched more than once", dispatches, err)
	}
	// The completion belongs to the first operation. Observing it is a new
	// tool call, even when both receipts carry the same execution ID.
	var linked bool
	if err := app.fixture.db.QueryRow(`SELECT
    EXISTS(SELECT 1 FROM audit_logs WHERE action='ai.execution.result_consumed' AND detail->>'operation_id'=$1)
    AND EXISTS(SELECT 1 FROM audit_logs WHERE action='execution.output.read' AND target=$2 AND detail->>'operation_id'=$3)`,
		fmt.Sprintf("exec:%d", executionID), fmt.Sprint(executionID), fmt.Sprintf("tool:%d", turn.Tools[0].ID)).Scan(&linked); err != nil || !linked {
		t.Fatalf("incorrect background execution and output-read correlation: %v", err)
	}
}
