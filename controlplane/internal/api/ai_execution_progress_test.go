package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

type progressStreamItem struct {
	event executionProgressEvent
	err   error
}

func openProgressStream(t *testing.T, ctx context.Context, app *executionApp, conversation idgen.ID, token string) (*http.Response, <-chan progressStreamItem) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/ai/conversations/%d/execution/events", app.server.URL, conversation), nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	items := make(chan progressStreamItem, 8)
	if response.StatusCode != http.StatusOK {
		return response, items
	}
	go func() {
		defer close(items)
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event executionProgressEvent
			err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event)
			select {
			case items <- progressStreamItem{event: event, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case items <- progressStreamItem{err: err}:
			case <-ctx.Done():
			}
		}
	}()
	return response, items
}

func nextProgressEvent(t *testing.T, ctx context.Context, items <-chan progressStreamItem) executionProgressEvent {
	t.Helper()
	select {
	case item, ok := <-items:
		if !ok || item.err != nil {
			t.Fatalf("execution observer ended: open=%t error=%v", ok, item.err)
		}
		return item.event
	case <-ctx.Done():
		t.Fatal("execution observer timed out", ctx.Err())
		return executionProgressEvent{}
	}
}

// This uses real PostgreSQL, authentication, the HTTP SSE route and an isolated
// mTLS Agent process. A bounded fixed-output command runs; no model is
// called and the production five-minute foreground threshold is unchanged.
func TestAIExecutionProgressRealAgentObserver(t *testing.T) {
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
	call := func(action string, input operation.ExecutionRequest) (operation.ExecutionOutcome, error) {
		raw, _ := json.Marshal(input)
		return app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, action, raw, approve)
	}
	completed := make(chan error, 1)
	go func() {
		outcome, err := call("execute_shell", operation.ExecutionRequest{
			Transport: "agent", HostID: host, CWD: app.directory,
			Command:     "printf 'first\\n'; sleep 6; printf 'second\\n'",
			Description: "Observe the original isolated command", Reason: "Verify live output without consuming completion",
		})
		if err == nil && outcome.Failed {
			err = fmt.Errorf("command failed: %s", outcome.Data)
		}
		completed <- err
	}()
	response, items := openProgressStream(t, ctx, app, conversation.ID, app.token)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") || response.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatal("execution observation was not a private SSE stream", response.StatusCode, response.Header)
	}
	if event := nextProgressEvent(t, ctx, items); event.Type != "ready" {
		t.Fatalf("missing initial observer readiness: %+v", event)
	}
	var executionID idgen.ID
	for executionID == 0 {
		event := nextProgressEvent(t, ctx, items)
		select {
		case err := <-completed:
			t.Fatal("execution returned before its fixed wait", err)
		default:
		}
		if event.Type != "execution" || event.Execution == nil {
			t.Fatalf("unexpected progress event: %+v", event)
		}
		if strings.Contains(string(event.Execution.Result), "first") {
			if event.Execution.Status != "running" || event.Execution.SessionID == 0 || event.Execution.Description != "Observe the original isolated command" {
				t.Fatalf("foreground output lost execution identity: %+v", event.Execution)
			}
			executionID = event.Execution.ExecutionID
		}
	}
	// A full snapshot does not repeat on the next unchanged one-second tick.
	quiet := time.NewTimer(1300 * time.Millisecond)
	select {
	case item := <-items:
		quiet.Stop()
		t.Fatalf("unchanged execution snapshot repeated: %+v", item)
	case <-quiet.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-completed:
		t.Fatal("closing the observer ended the original command", err)
	default:
	}
	var status string
	if err := app.fixture.db.QueryRow("SELECT status FROM execution_operations WHERE id=$1", executionID).Scan(&status); err != nil || status != "running" {
		t.Fatal("observer disconnect changed the original execution", status, err)
	}
	response, items = openProgressStream(t, ctx, app, conversation.ID, app.token)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || nextProgressEvent(t, ctx, items).Type != "ready" {
		t.Fatal("could not reconnect to original execution")
	}
	event := nextProgressEvent(t, ctx, items)
	if event.Execution == nil || event.Execution.ExecutionID != executionID || event.Execution.Status != "running" || !strings.Contains(string(event.Execution.Result), "first") {
		t.Fatalf("reconnect did not restore current full snapshot: %+v", event)
	}
	for event.Execution.Status == "running" {
		event = nextProgressEvent(t, ctx, items)
		if event.Execution == nil || event.Execution.ExecutionID != executionID {
			t.Fatalf("terminal output lost execution identity: %+v", event)
		}
	}
	var result struct {
		Result struct {
			Stdout       string `json:"stdout"`
			OutcomeKnown bool   `json:"outcome_known"`
		} `json:"result"`
	}
	if event.Execution.Status != "completed" || json.Unmarshal(event.Execution.Result, &result) != nil || result.Result.Stdout != "first\nsecond\n" || !result.Result.OutcomeKnown {
		t.Fatalf("observer lost known terminal output: %s", event.Execution.Result)
	}
	if err := <-completed; err != nil {
		t.Fatal(err)
	}
	// An observer cannot consume a pending completion or create an AI turn.
	if _, err := app.fixture.db.Exec(`INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status)
VALUES($1,$2,$3,'pending') ON CONFLICT(execution_id) DO UPDATE SET status='pending'`, executionID, conversation.ID, actor.ID); err != nil {
		t.Fatal(err)
	}
	terminal, terminalItems := openProgressStream(t, ctx, app, conversation.ID, app.token)
	defer terminal.Body.Close()
	if terminal.StatusCode != 200 || nextProgressEvent(t, ctx, terminalItems).Type != "ready" {
		t.Fatal("terminal execution could not be observed on reconnect")
	}
	if got := nextProgressEvent(t, ctx, terminalItems); got.Execution == nil || got.Execution.Status != "completed" || got.Execution.ExecutionID != executionID {
		t.Fatalf("terminal ledger was not retained: %+v", got)
	}
	var turns int
	if err := app.fixture.db.QueryRow("SELECT count(*) FROM ai_turns WHERE conversation_id=$1", conversation.ID).Scan(&turns); err != nil || turns != 0 {
		t.Fatal("output observer invoked an AI turn", turns, err)
	}
	if err := app.fixture.db.QueryRow("SELECT status FROM ai_execution_notifications WHERE execution_id=$1", executionID).Scan(&status); err != nil || status != "pending" {
		t.Fatal("output observer consumed completion", status, err)
	}
	if _, err := app.fixture.db.Exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", actor.ID, host); err != nil {
		t.Fatal(err)
	}
	if removed := nextProgressEvent(t, ctx, terminalItems); removed.Type != "removed" || removed.ExecutionID != executionID || removed.Execution != nil {
		t.Fatalf("revocation did not remove only the unavailable output: %+v", removed)
	}
	unauthenticated, _ := openProgressStream(t, ctx, app, conversation.ID, "")
	defer unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatal("anonymous observer was accepted", unauthenticated.StatusCode)
	}
	other, password, err := app.fixture.auth.CreateUser(ctx, "execution-progress-other")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := app.fixture.auth.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	forbidden, _ := openProgressStream(t, ctx, app, conversation.ID, otherToken)
	defer forbidden.Body.Close()
	body, err := io.ReadAll(forbidden.Body)
	if err != nil || forbidden.StatusCode < 400 || strings.Contains(string(body), "first") || strings.HasPrefix(forbidden.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("another user's observer exposed output: status=%d body=%s error=%v", forbidden.StatusCode, body, err)
	}
}
