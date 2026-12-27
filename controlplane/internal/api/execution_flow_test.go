package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func (app *executionApp) request(t *testing.T, method, path string, data any, expected int) []byte {
	t.Helper()
	encoded, _ := json.Marshal(data)
	req, _ := http.NewRequest(method, app.server.URL+path, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: app.token})
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != expected {
		t.Fatalf("%s %s: %d %s %v", method, path, response.StatusCode, body, err)
	}
	return body
}

// The provider controls tool selection; real API/Agent/SSH/PG enforce execution
// and approval boundaries. This is not a vendor-model planning/review test.
func TestExecutionRealAIApprovalAndStateFlow(t *testing.T) {
	app := newExecutionApp(t, false)
	var modelSaved bool
	if err := app.fixture.db.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM audit_logs WHERE action='ai.model.save' AND target=$1 AND detail->>'outcome'='succeeded'
	)`, fmt.Sprint(app.model)).Scan(&modelSaved); err != nil || !modelSaved {
		t.Fatalf("missing successful model save audit: %v", err)
	}
	for _, scenario := range []struct {
		name, prompt string
		mode         operation.Mode
		calls        int
	}{
		{"agent", "验收 Agent 状态保持", operation.ApproveForMe, 2},
		{"agent-probes", "持久探测状态验收", operation.RequestApproval, 3},
		{"ssh", "验收 SSH 状态隔离", operation.RequestApproval, 2},
		{"database", "验收数据库事务", operation.RequestApproval, 6},
		{"database-error", "SQLSTATE 验收", operation.RequestApproval, 1},
		{"database-read-only", "验收数据库事务", operation.FullAccess, 1},
		{"denied", "危险操作验收", operation.RequestApproval, 1},
		{"unbound-variable", "未绑定变量验收", operation.FullAccess, 1},
		{"unbound-delete", "未绑定组合删除验收", operation.FullAccess, 1},
		{"original-source", "原文状态验收", operation.ApproveForMe, 2},
		{"full-omit-reason", "理由验收 省略", operation.FullAccess, 1},
		{"full-unauthorized", "理由验收 省略 无授权", operation.FullAccess, 1},
		{"full-sql-omit-reason", "理由验收 省略 数据库", operation.FullAccess, 1},
		{"request-omit-reason", "理由验收 省略", operation.RequestApproval, 1},
		{"help-omit-reason", "理由验收 省略", operation.ApproveForMe, 1},
		{"request-with-reason", "理由验收 保留", operation.RequestApproval, 1},
		{"help-with-reason", "理由验收 保留", operation.ApproveForMe, 1},
		{"request-failed-with-reason", "理由验收 保留 失败命令", operation.RequestApproval, 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if scenario.name == "database" || scenario.name == "database-error" {
				app.allowSQL(t)
			}
			var conversation aichat.Conversation
			if err := json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &conversation); err != nil {
				t.Fatal(err)
			}
			base := fmt.Sprintf("/api/ai/conversations/%d", conversation.ID)
			app.request(t, "PUT", base+"/execution/mode", map[string]any{"mode": scenario.mode, "confirmed": true}, 204)
			beforeSSH := app.sshConnections.Load()
			body, _ := json.Marshal(map[string]any{"content": scenario.prompt})
			req, _ := http.NewRequest("POST", app.server.URL+base+"/messages", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: app.token})
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != 200 {
				t.Fatal("stream admission", response.StatusCode)
			}
			scanner := bufio.NewScanner(response.Body)
			scanner.Buffer(make([]byte, 4096), 4*1024*1024)
			var turn *aichat.Turn
			approved, denied := 0, 0
			for scanner.Scan() {
				line := scanner.Text()
				if !strings.HasPrefix(line, "data:") {
					continue
				}
				var event aichat.Event
				if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &event); err != nil {
					t.Fatal(err)
				}
				if event.Approval != nil {
					var envelope map[string]json.RawMessage
					var approval map[string]json.RawMessage
					_ = json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &envelope)
					_ = json.Unmarshal(envelope["approval"], &approval)
					if approval["reason"] != nil {
						t.Fatal("approval event exposed internal policy reason")
					}
					if event.Approval.Decision == "pending" {
						if strings.Contains(scenario.prompt, "理由验收") && event.Approval.Request.Reason != shellReasonFixture {
							t.Fatalf("approval did not preserve the supplied reason: %+v", event.Approval)
						}
						app.request(t, "POST", base+"/execution/decisions", map[string]any{"id": event.Approval.ID, "digest": event.Approval.Digest, "approve": true}, 204)
						approved++
					}
					if event.Approval.Decision == "denied" {
						denied++
					}
				}
				if event.Type == "done" {
					turn = event.Turn
				}
			}
			if scanner.Err() != nil || turn == nil || turn.Status != "completed" {
				t.Fatalf("run did not complete: %+v %v", turn, scanner.Err())
			}
			if len(turn.Tools) != scenario.calls {
				t.Fatalf("tool calls %d, expected %d: %+v", len(turn.Tools), scenario.calls, turn.Tools)
			}
			approvals := app.request(t, "GET", base+"/execution", nil, 200)
			var records struct {
				Operations []map[string]json.RawMessage `json:"operations"`
			}
			if err := json.Unmarshal(approvals, &records); err != nil {
				t.Fatal(err)
			}
			for _, record := range records.Operations {
				if record["reason"] != nil {
					t.Fatal("approval API exposed internal policy reason")
				}
			}
			for index, tool := range turn.Tools {
				if strings.Contains(scenario.prompt, "理由验收") {
					checkShellReasonFlow(t, app, scenario.name, conversation.ID, tool, approved, denied, approvals)
					continue
				}
				expected := "completed"
				if (scenario.name == "denied" || scenario.name == "database-error" || scenario.name == "database-read-only") && index == 0 {
					expected = "failed"
				}
				if tool.Status != expected {
					t.Fatalf("tool %s: %s %s", tool.Name, tool.Status, tool.Result)
				}
			}
			switch scenario.name {
			case "agent":
				if approved != 2 || !bytes.Contains(turn.Tools[1].Result, []byte(filepath.Join(app.directory, "child"))) {
					t.Fatal("Agent state not retained", approved, string(turn.Tools[1].Result))
				}
			case "agent-probes":
				if approved != 3 || denied != 0 || conversation.ToolVersion != operation.InlineSessionToolVersion {
					t.Fatal("probe requests did not use the expected V12 approval flow", approved, denied, conversation.ToolVersion)
				}
				checkPersistentProbeResults(t, turn.Tools, filepath.Join(app.directory, "child"))
			case "ssh":
				if approved != 2 || app.sshConnections.Load()-beforeSSH != 2 || !bytes.Contains(turn.Tools[1].Result, []byte(app.directory)) || !bytes.Contains(turn.Tools[1].Result, []byte("不保留")) {
					t.Fatal("SSH state boundary missing", approved, string(turn.Tools[1].Result))
				}
				var linked int
				if err := app.fixture.db.QueryRow(`SELECT count(DISTINCT a.detail->>'operation_id')
 FROM audit_logs a JOIN ai_tool_calls c ON a.detail->>'operation_id'='tool:'||c.id::text
 WHERE c.turn_id=$1 AND a.action='ssh.execution.requested'`, turn.ID).Scan(&linked); err != nil || linked != 2 {
					t.Fatalf("SSH channel audit did not follow the two distinct commands: %d %v", linked, err)
				}
			case "database-read-only":
				if approved != 0 || len(records.Operations) != 0 || !bytes.Contains(turn.Tools[0].Result, []byte(`"code":"access_denied"`)) {
					t.Fatal("full access exceeded the read-only grant")
				}
			case "database":
				before, after := executionRows(turn.Tools[3].Result), executionRows(turn.Tools[5].Result)
				if approved != 6 || len(before) != 2 || len(after) != 2 || before[0] != after[0] || fmt.Sprint(after[1]) != "24" {
					t.Fatal("database connection/transaction lost", approved, before, after)
				}
			case "database-error":
				var failure struct {
					Code   string `json:"code"`
					Result struct {
						Result struct {
							Code    string `json:"error_code"`
							Message string `json:"error_message"`
						} `json:"result"`
					} `json:"result"`
				}
				if json.Unmarshal(turn.Tools[0].Result, &failure) != nil || failure.Code != "22012" || failure.Result.Result.Code != "22012" || failure.Result.Result.Message != "division by zero" {
					t.Fatalf("native SQLSTATE or diagnostic lost: %s", turn.Tools[0].Result)
				}
			case "denied":
				if string(turn.Tools[0].Result) != `{"code":"protected_path","denied":true}` {
					t.Fatalf("internal policy exposed in tool result: %s", turn.Tools[0].Result)
				}
				if approved != 0 || denied != 1 {
					t.Fatal("explicit request-mode boundary prompted or allowed", approved, denied)
				}
				if content, err := os.ReadFile(filepath.Join(app.directory, "preserve-me")); err != nil || string(content) != "retained" {
					t.Fatal("denied operation dispatched", err)
				}
			case "unbound-variable", "unbound-delete":
				if approved != 0 || denied != 0 {
					t.Fatalf("Full added semantic review or approval: %d %d", approved, denied)
				}
				var dispatched int
				if err := app.fixture.db.QueryRow("SELECT count(*) FROM execution_operations WHERE tool_id=$1 AND started_at IS NOT NULL", turn.Tools[0].ID).Scan(&dispatched); err != nil || dispatched != 1 {
					t.Fatal("approved original request did not reach dispatch exactly once", dispatched, err)
				}
				if scenario.name == "unbound-delete" {
					if _, err := os.Stat(filepath.Join(app.directory, "preserve-me")); !os.IsNotExist(err) {
						t.Fatal("approved exact deletion was replaced by a compiler or not executed", err)
					}
				}
			case "original-source":
				if approved != 2 || denied != 0 || !bytes.Contains(turn.Tools[1].Result, []byte("kept:"+filepath.Join(app.directory, "child"))) {
					t.Fatalf("original function/variable/CWD semantics were replaced: %d %d %s", approved, denied, turn.Tools[1].Result)
				}
			}
		})
	}
}

func checkShellReasonProviderRequest(t *testing.T, tools []aitools.Definition, fullAccess bool) {
	t.Helper()
	for _, name := range []string{"asset_execute_shell", "database_execute_sql"} {
		found := false
		for _, tool := range tools {
			if tool.Name != name {
				continue
			}
			found = true
			var schema struct {
				Required   []string `json:"required"`
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			}
			optional := fullAccess && name == "asset_execute_shell"
			if json.Unmarshal(tool.Parameters, &schema) != nil || !slices.Contains(schema.Required, "description") ||
				slices.Contains(schema.Required, "reason") == optional ||
				strings.Contains(schema.Properties["reason"].Description, "Omit for direct Full Access Shell execution") != optional {
				t.Errorf("unexpected model-visible schema for %s (full=%t): %s", name, fullAccess, tool.Parameters)
			}
			break
		}
		if !found {
			t.Errorf("missing tool %s", name)
		}
	}
}

func checkShellReasonFlow(t *testing.T, app *executionApp, scenario string, conversation idgen.ID, tool aichat.ToolView, approved, denied int, rawApprovals []byte) {
	t.Helper()
	var history struct {
		Operations []operation.ApprovalView `json:"operations"`
	}
	if err := json.Unmarshal(rawApprovals, &history); err != nil {
		t.Fatal(err)
	}
	switch scenario {
	case "request-omit-reason", "help-omit-reason", "full-sql-omit-reason", "full-unauthorized":
		wantCode := "execution_intent_required"
		if scenario == "full-unauthorized" {
			wantCode = "access_denied"
		}
		if tool.Status != "failed" || !bytes.Contains(tool.Result, []byte(`"`+wantCode+`"`)) || approved != 0 || denied != 0 || len(history.Operations) != 0 {
			t.Fatalf("request reached approval/dispatch or failed for another cause: %s %+v", tool.Result, history.Operations)
		}
		return
	}
	if len(history.Operations) != 1 || denied != 0 {
		t.Fatalf("expected one visible operation: %+v", history.Operations)
	}
	view := history.Operations[0]
	wantStatus, command, reason, wantApproved := "completed", "pwd -P", shellReasonFixture, 1
	exitCode := 0
	if scenario == "full-omit-reason" {
		reason, wantApproved = "", 0
	}
	if scenario == "request-failed-with-reason" {
		wantStatus, command, exitCode = "failed", "cat ./missing-reason-probe", 1
	}
	if tool.Status != wantStatus || view.Status != wantStatus || view.ToolID != tool.ID || view.Decision != "allowed" ||
		view.Target != "执行验收主机" || view.Request.Command != command || view.Request.Reason != reason || approved != wantApproved {
		t.Fatalf("wrong execution or approval record: approved=%d tool=%+v operation=%+v", approved, tool, view)
	}
	var result struct {
		Result struct {
			ExitCode     int  `json:"exit_code"`
			OutcomeKnown bool `json:"outcome_known"`
		} `json:"result"`
	}
	if json.Unmarshal(tool.Result, &result) != nil || !result.Result.OutcomeKnown || result.Result.ExitCode != exitCode {
		t.Fatalf("expected real Shell result with exit %d: %s", exitCode, tool.Result)
	}
	var audited bool
	err := app.fixture.db.QueryRow(`SELECT EXISTS(
    SELECT 1 FROM execution_operations o JOIN execution_sessions s ON s.id=o.execution_session_id
    JOIN users u ON u.id=o.user_id
    WHERE o.id=$1 AND o.tool_id=$2 AND o.conversation_id=$3 AND s.resource_kind='host' AND s.resource_id=$4
      AND u.username=$5 AND o.action='execute_shell' AND o.started_at IS NOT NULL AND o.finished_at IS NOT NULL
      AND o.encrypted_result IS NOT NULL AND o.requires_approval=$6 AND o.status=$7
      AND (SELECT count(DISTINCT action) FROM audit_logs
           WHERE detail->>'operation_id'='tool:'||o.tool_id::text
             AND action IN ('ai.tool.start','ai.tool.finish') AND detail->>'execution_label'='asset_execute_shell')=2
      AND (SELECT count(*) FROM audit_logs WHERE target=o.id::text
           AND detail->>'operation_id'='tool:'||o.tool_id::text
           AND action='execution.approval.allowed')=CASE WHEN $6 THEN 1 ELSE 0 END
      AND (SELECT count(DISTINCT a.action) FROM audit_logs a WHERE a.actor=u.username AND a.target=o.id::text
           AND a.detail->>'actor_id'=u.id::text AND a.detail->>'operation_id'='tool:'||o.tool_id::text
           AND ((a.action='execution.dispatched' AND a.detail->>'outcome'='dispatched')
                OR (a.action='execution.' || $7::text AND a.detail->>'outcome'=
                    CASE WHEN $7::text='completed' THEN 'succeeded' ELSE 'failed' END)))=2
)`, view.ID, tool.ID, conversation, app.host, app.username, wantApproved > 0, wantStatus).Scan(&audited)
	if err != nil || !audited {
		t.Fatalf("missing bound execution ledger or dispatch/result audit: %v", err)
	}
}

func checkShellProbeProviderRequest(t *testing.T, input []map[string]json.RawMessage, tools []aitools.Definition) {
	t.Helper()
	var system string
	if len(input) == 0 || string(input[0]["role"]) != `"system"` || json.Unmarshal(input[0]["content"], &system) != nil {
		t.Error("missing system prompt in Responses request")
		return
	}
	for _, want := range []string{
		"session_id reuses only the target binding",
		"capture and report each probe's output and exit code separately",
		"use an explicit subshell and exit there",
		"omit host_id, transport, connection_id, and cwd",
	} {
		if !strings.Contains(system, want) {
			t.Errorf("sent system prompt is missing %q", want)
		}
	}
	for _, tool := range tools {
		if tool.Name != "asset_execute_shell" {
			continue
		}
		var schema struct {
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		}
		if err := json.Unmarshal(tool.Parameters, &schema); err != nil ||
			!slices.Equal(schema.Required, []string{"command", "description", "reason"}) ||
			schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) != 12 {
			t.Errorf("unexpected model-facing Shell schema: %s", tool.Parameters)
		}
		for _, field := range []string{"command", "description", "reason", "session_id", "transport", "host_id", "connection_id", "cwd", "private_output", "credential_ref", "private_input_ref", "input_purpose"} {
			if schema.Properties[field] == nil {
				t.Errorf("model-facing Shell schema lost %s", field)
			}
		}
		for _, want := range []string{"Agent execution retains its working directory (cwd), variables, and functions", "SSH uses a new POSIX shell each call", "do not use exit, exec", "do not wrap every command in a subshell", "withholds stdout/stderr and delivers FD3 text only"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("sent Shell tool description is missing %q", want)
			}
		}
		t.Logf("V12 asset_execute_shell description from Responses request: %s", tool.Description)
		return
	}
	t.Error("missing asset_execute_shell in Responses request")
}

func checkPersistentProbeResults(t *testing.T, tools []aichat.ToolView, cwd string) {
	t.Helper()
	var session idgen.ID
	var host idgen.ID
	for i, tool := range tools {
		var response struct {
			Session operation.ExecutionSessionView `json:"session"`
			Result  struct {
				Stdout         string `json:"stdout"`
				Stderr         string `json:"stderr"`
				ExitCode       *int   `json:"exit_code"`
				OutcomeKnown   bool   `json:"outcome_known"`
				StatePreserved bool   `json:"state_preserved"`
			} `json:"result"`
		}
		if err := json.Unmarshal(tool.Result, &response); err != nil || response.Session.ID == 0 ||
			response.Session.State != "active" || response.Session.Transport != "agent" || !response.Result.StatePreserved ||
			!response.Result.OutcomeKnown || response.Result.ExitCode == nil || *response.Result.ExitCode != 0 {
			t.Fatalf("probe step %d lost its active Agent Shell: %s (%v)", i+1, tool.Result, err)
		}
		var args operation.ExecutionRequest
		if err := json.Unmarshal(tool.Arguments, &args); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			session, host = response.Session.ID, response.Session.Resource.ID
			if args.SessionID != 0 || host == 0 || args.HostID != host || args.Transport != "agent" || args.CWD != filepath.Dir(cwd) {
				t.Fatal("first probe step did not bind the test Agent explicitly", args)
			}
			continue
		}
		if response.Session.ID != session || response.Session.Resource.ID != host || args.SessionID != session ||
			args.HostID != 0 || args.Transport != "" || args.ConnectionID != 0 || args.CWD != "" {
			t.Fatal("probe changed target or did not use the original session", args, response.Session)
		}
		if i == 1 && (response.Result.Stdout != cwd+"\ncwd_exit=0\nmissing_exit=1\n" || !strings.Contains(response.Result.Stderr, "missing-probe-file")) {
			t.Fatalf("probe outputs or individual statuses were lost: %s", tool.Result)
		}
		if i == 2 && response.Result.Stdout != "cwd="+cwd+"\nvariable=retained\n" {
			t.Fatalf("follow-up lost cwd or Shell variable: %s", tool.Result)
		}
	}
}

func executionRows(raw []byte) []any {
	var value any
	_ = json.Unmarshal(raw, &value)
	var find func(any) []any
	find = func(value any) []any {
		switch item := value.(type) {
		case map[string]any:
			if rows, ok := item["rows"].([]any); ok && len(rows) > 0 {
				if row, ok := rows[0].([]any); ok {
					return row
				}
			}
			for _, child := range item {
				if found := find(child); found != nil {
					return found
				}
			}
		case []any:
			for _, child := range item {
				if found := find(child); found != nil {
					return found
				}
			}
		}
		return nil
	}
	return find(value)
}
