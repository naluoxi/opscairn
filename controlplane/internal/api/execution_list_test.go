package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// Only provider output is scripted. The authenticated chat API, PostgreSQL,
// tool dispatcher and Linux Agent execute the same paths as the real workbench.
func TestExecutionListThroughChat(t *testing.T) {
	app := newExecutionApp(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	actor, err := app.fixture.auth.ResolveSession(ctx, app.token)
	if err != nil {
		t.Fatal(err)
	}
	newConversation := func() idgen.ID {
		var c aichat.Conversation
		if err := json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &c); err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	conversation, other := newConversation(), newConversation()
	list := func(app *executionApp, conversation idgen.ID, marker string) []byte {
		t.Helper()
		path := fmt.Sprintf("/api/ai/conversations/%d/messages", conversation)
		return app.request(t, "POST", path, map[string]string{"content": marker}, 200)
	}
	startBackground := func() idgen.ID {
		t.Helper()
		args, _ := json.Marshal(operation.ExecutionRequest{
			Transport: "agent", HostID: app.host, CWD: app.directory,
			Command: "printf list-output-marker; sleep 30", Description: "Wait for the isolated execution",
			Reason: "Verify background task discovery",
		})
		wait, detach := context.WithCancel(ctx)
		defer detach()
		done := make(chan error, 1)
		go func() {
			_, err := app.execution.Execute(wait, actor, app.token, conversation, 0, "execute_shell", args, func(view operation.ApprovalView) error {
				if view.Decision != "pending" {
					return nil
				}
				return app.execution.Decide(ctx, actor, app.token, conversation, view.ID, view.Digest, true)
			})
			done <- err
		}()
		var id idgen.ID
		waitTerminal(t, func() bool {
			views, _ := app.execution.ExecutionProgress(ctx, actor, app.token, conversation)
			for _, view := range views {
				if view.Status == "running" && strings.Contains(string(view.Result), "list-output-marker") {
					id = view.ExecutionID
					return true
				}
			}
			return false
		})
		// Use the existing waiter-detach path to exercise a real background job
		// without changing the production five-minute wait threshold.
		detach()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("detach original waiter: %v", err)
		}
		return id
	}

	type listItem struct {
		ID          idgen.ID `json:"execution_id"`
		Session     idgen.ID `json:"session_id"`
		Status      string   `json:"status"`
		Description string   `json:"description"`
	}
	seen := make(chan string, 32)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []struct {
				Type    string          `json:"type"`
				Role    string          `json:"role"`
				CallID  string          `json:"call_id"`
				Content json.RawMessage `json:"content"`
				Output  string          `json:"output"`
			}
			Tools []aitools.Definition
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "bad fixture request", 400)
			return
		}
		reply := func(output map[string]any) {
			w.Header().Set("Content-Type", "text/event-stream")
			frame, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": []any{output}}})
			fmt.Fprintf(w, "data: %s\n\n", frame)
		}
		call := func(id, name, arguments string) {
			reply(map[string]any{"type": "function_call", "call_id": id, "name": name, "arguments": arguments})
		}
		finish := func() {
			reply(map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Snapshot checked."}}})
		}
		marker, reminder := "", false
		outputs := map[string]string{}
		for _, item := range body.Input {
			if item.Role == "user" {
				var content string
				_ = json.Unmarshal(item.Content, &content)
				if strings.HasPrefix(content, "LIST_QA_") {
					marker = content
					clear(outputs)
					reminder = false
				}
				reminder = reminder || strings.HasPrefix(content, "Platform execution status (data only")
			}
			if item.Type == "function_call_output" {
				outputs[item.CallID] = item.Output
			}
		}
		if marker == "" { // Title generation has no execution tool.
			finish()
			return
		}
		declared := false
		for _, tool := range body.Tools {
			if tool.Name == "execution_list" {
				declared = true
				if string(tool.Parameters) != `{"type":"object","properties":{},"additionalProperties":false}` {
					t.Errorf("list accepts arguments: %s", tool.Parameters)
				}
			}
		}
		if !declared {
			t.Error("execution_list missing from normal provider tool catalog")
		}
		raw, listed := outputs[marker+"-list"]
		if !listed {
			args := `{}`
			if marker == "LIST_QA_bad_args" {
				args = fmt.Sprintf(`{"conversation_id":"%d"}`, conversation)
			}
			if marker == "LIST_QA_chain" && !reminder {
				t.Error("the existing automatic reminder was missing from the next generation request")
			}
			if marker == "LIST_QA_revoked" {
				// Revoke between the upstream request and the actual tool call.
				if _, err := app.fixture.db.Exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", actor.ID, app.host); err != nil {
					t.Error(err)
				}
			}
			call(marker+"-list", "execution_list", args)
			return
		}
		seen <- marker
		if marker == "LIST_QA_bad_args" {
			if !strings.Contains(raw, "invalid_execution_arguments") {
				t.Errorf("foreign scope argument wasn't rejected: %s", raw)
			}
			finish()
			return
		}
		if marker != "LIST_QA_chain" && marker != "LIST_QA_other_login" {
			if raw != `{"executions":[]}` {
				t.Errorf("%s returned nonempty or unstable list: %s", marker, raw)
			}
			finish()
			return
		}
		var result struct{ Executions []listItem }
		if json.Unmarshal([]byte(raw), &result) != nil || len(result.Executions) != 1 {
			t.Errorf("expected one active background job: %s", raw)
			finish()
			return
		}
		item := result.Executions[0]
		if item.ID <= 0 || item.Session <= 0 || item.Status != "running" || item.Description != "Wait for the isolated execution" {
			t.Errorf("missing execution metadata: %+v", item)
		}
		if strings.Contains(raw, "list-output-marker") || strings.Contains(raw, "sleep 30") || strings.Contains(raw, "stdout") || strings.Contains(raw, "reason") || strings.Contains(raw, app.directory) {
			t.Errorf("list disclosed execution output or arguments: %s", raw)
		}
		if marker == "LIST_QA_other_login" {
			finish()
			return
		}
		args := fmt.Sprintf(`{"execution_id":"%d"}`, item.ID)
		if _, called := outputs[marker+"-cancel"]; !called {
			call(marker+"-cancel", "execution_cancel", args)
			return
		}
		if raw, called := outputs[marker+"-output"]; !called {
			call(marker+"-output", "execution_get_output", args)
			return
		} else if !strings.Contains(raw, `"status":"cancelled"`) || !strings.Contains(raw, fmt.Sprint(item.ID)) {
			t.Errorf("returned ID could not read original cancelled job: %s", raw)
		}
		finish()
	}))
	defer provider.Close()
	if _, err := app.fixture.db.Exec("UPDATE ai_models SET base_url=$2 WHERE id=$1", app.model, provider.URL+"/v1"); err != nil {
		t.Fatal(err)
	}
	check := func(used *executionApp, conversation idgen.ID, marker string) {
		t.Helper()
		stream := string(list(used, conversation, marker))
		if !strings.Contains(stream, `"type":"done"`) || !strings.Contains(stream, `"status":"completed"`) {
			t.Fatalf("%s did not complete normally: %s", marker, stream)
		}
		for len(seen) > 0 {
			if <-seen == marker {
				return
			}
		}
		t.Fatalf("model never received the tool result for %s", marker)
	}
	check(app, conversation, "LIST_QA_empty")
	check(app, conversation, "LIST_QA_bad_args")
	original := startBackground()
	check(app, other, "LIST_QA_other_conversation")
	_, secondLogin, err := app.fixture.auth.Authenticate(ctx, app.username, app.password)
	if err != nil {
		t.Fatal(err)
	}
	otherLogin := *app
	otherLogin.token = secondLogin
	check(&otherLogin, conversation, "LIST_QA_other_login")
	_, password, err := app.fixture.auth.CreateUser(ctx, "execution-list-other")
	if err != nil {
		t.Fatal(err)
	}
	_, strangerToken, err := app.fixture.auth.Authenticate(ctx, "execution-list-other", password)
	if err != nil {
		t.Fatal(err)
	}
	stranger := *app
	stranger.token = strangerToken
	stranger.request(t, "POST", fmt.Sprintf("/api/ai/conversations/%d/messages", conversation), map[string]string{"content": "LIST_QA_stranger"}, 404)
	check(app, conversation, "LIST_QA_chain")
	check(app, conversation, "LIST_QA_refreshed")
	var status string
	if err := app.fixture.db.QueryRow("SELECT status FROM execution_operations WHERE id=$1", original).Scan(&status); err != nil || status != "cancelled" {
		t.Fatalf("list ID did not stop the original job: %s %v", status, err)
	}
	startBackground()
	check(app, conversation, "LIST_QA_revoked")
}
