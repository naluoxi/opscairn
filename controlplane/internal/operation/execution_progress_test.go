package operation

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

type executionProgressFixture struct {
	db       *sql.DB
	audit    *auth.Service
	actor    *auth.User
	password string
	token    string
	vault    *credential.Vault
	service  *ExecutionService
	job      *shellExecutionJob
}

// Progress uses real PostgreSQL, authentication and authorization. The owned
// job is a fixture; no model, Agent or remote shell is started by these tests.
func newExecutionProgressFixture(t *testing.T) *executionProgressFixture {
	t.Helper()
	return executionProgressFixtureForVersion(t, currentResultVersion)
}

func executionProgressFixtureForVersion(t *testing.T, version resultVersion) *executionProgressFixture {
	t.Helper()
	db := backgroundDatabase(t)
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(980)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	actor, password, err := audit.CreateUser(context.Background(), "progress-owner")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(context.Background(), actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key)
VALUES(1,'progress fixture','responses','http://127.0.0.1:1/v1','fixture','fixture',1,'default','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_conversations(id,user_id,model_id,model_version,title,tool_version)
VALUES(8,$1,1,1,'execution progress',5),(9,$1,1,1,'another conversation',5)`, actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES(7,'execution progress host')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES(7,$1,true)", actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status)
VALUES(11,8,$1,'observe the current process','running'),(12,8,$1,'observe the previous process','completed')`, actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments)
VALUES(31,11,'current-shell','asset_execute_shell','running',''),(32,12,'previous-shell','asset_execute_shell','completed','')`); err != nil {
		t.Fatal(err)
	}
	binding := executionBinding{
		ExecutionSessionView: ExecutionSessionView{ID: 21, Transport: "agent", Resource: ResourceRef{Kind: "host", ID: 7}, CWD: "/tmp", State: "active", Revision: 3},
		AgentID:              "offline-progress-agent", Instance: strings.Repeat("a", 48), RemoteID: strings.Repeat("b", 32), Sequence: 1, ExecutionID: 41,
	}
	bindingJSON, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO execution_sessions(id,user_id,session_hash,conversation_id,transport,resource_kind,resource_id,encrypted_binding,state,revision)
VALUES(21,$1,$2,8,'agent','host',7,$3,'active',3)`, actor.ID, secrets.Hash(token), vault.Seal("execution-session:21", bindingJSON)); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []struct {
		id          idgen.ID
		tool        idgen.ID
		status      string
		description string
		stdout      string
	}{
		{41, 31, "running", "Observe current process", "stale ledger snapshot"},
		{42, 32, "completed", "Observe previous process", "retained terminal output"},
	} {
		original := binding
		original.Sequence, original.ExecutionID = 0, 0
		sealed, err := json.Marshal(sealedExecution{
			Action: "execute_shell", Binding: original, PolicyVersion: 1, ResultVersion: version,
			Request: ExecutionRequest{SessionID: 21, Command: "fixture command", Description: operation.description, Reason: "Check original execution"},
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := json.Marshal(map[string]any{
			"execution_id": operation.id, "status": operation.status, "running": operation.status == "running",
			"session": binding.ExecutionSessionView,
			"result":  execution.Result{Sequence: 1, ExitCode: 0, OutcomeKnown: operation.status == "completed", StatePreserved: true, Stdout: operation.stdout},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO execution_operations(id,user_id,session_hash,conversation_id,tool_id,execution_session_id,action,encrypted_request,request_sha256,mode,policy_version,requires_approval,mandatory,reason,decision,status,encrypted_result,expires_at,started_at,finished_at)
VALUES($1,$2,$3,8,$4,21,'execute_shell',$5,'progress-fixture','full',1,false,false,'','allowed',$6,$7,now()+interval '1 hour',now(),CASE WHEN $6='completed' THEN now() ELSE NULL END)`,
			operation.id, actor.ID, secrets.Hash(token), operation.tool, vault.Seal(operationAAD(operation.id), sealed), operation.status,
			vault.Seal("execution-result:"+fmt.Sprint(operation.id), result)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status)
VALUES(41,8,$1,'waiting'),(42,8,$1,'pending')`, actor.ID); err != nil {
		t.Fatal(err)
	}
	service := NewExecutionService(db, ids, vault, authz.NewService(db, audit, ids), audit, agentapi.NewHub(), nil, nil)
	t.Cleanup(service.Close)
	job := backgroundJob()
	t.Cleanup(job.cancel)
	job.actor, job.token, job.binding = *actor, token, binding
	job.toolID = 31
	job.request = ExecutionRequest{SessionID: 21, Command: "fixture command", Description: "Observe current process", Reason: "Check original execution"}
	job.result.Stdout = "fresh foreground output"
	job.background = false
	job.item = &managedExecution{
		owner: actor.ID, login: secrets.Hash(token), conversation: 8,
		binding: binding, touched: time.Now(), job: job,
	}
	service.mu.Lock()
	service.jobs[job.id] = job
	service.mu.Unlock()
	return &executionProgressFixture{db: db, audit: audit, actor: actor, password: password, token: token, vault: vault, service: service, job: job}
}

func TestExecutionProgressIncludesForegroundAndRetainedTerminal(t *testing.T) {
	f := newExecutionProgressFixture(t)
	completions := make(chan struct{}, 1)
	f.service.WithCompletionHandler(func(*auth.User, string, idgen.ID, BackgroundExecutionView) {
		completions <- struct{}{}
	})
	for i := 0; i < 2; i++ {
		views, err := f.service.ExecutionProgress(context.Background(), f.actor, f.token, 8)
		if err != nil {
			t.Fatal(err)
		}
		if len(views) != 2 {
			t.Fatalf("progress lost foreground or retained terminal execution: got %d", len(views))
		}
		for _, view := range views {
			var got struct {
				ExecutionID idgen.ID         `json:"execution_id"`
				Status      string           `json:"status"`
				Running     bool             `json:"running"`
				Result      execution.Result `json:"result"`
			}
			if err := json.Unmarshal(view.Result, &got); err != nil {
				t.Fatal(err)
			}
			if view.SessionID != 21 || view.Reason != "Check original execution" || got.ExecutionID != view.ExecutionID || got.Status != view.Status {
				t.Fatalf("progress lost original execution binding: %+v", view)
			}
			switch view.ExecutionID {
			case 41:
				if view.ToolID != 31 || view.Status != "running" || view.Description != "Observe current process" || !got.Running || got.Result.Stdout != "fresh foreground output" {
					t.Fatalf("foreground snapshot did not replace stale ledger output: %+v", view)
				}
			case 42:
				if view.ToolID != 32 || view.Status != "completed" || view.Description != "Observe previous process" || got.Running || !got.Result.OutcomeKnown || got.Result.Stdout != "retained terminal output" {
					t.Fatalf("retained terminal execution lost its tool or output: %+v", view)
				}
			default:
				t.Fatalf("unexpected execution %v", view.ExecutionID)
			}
		}
	}
	var reads int
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='execution.output.read'").Scan(&reads); err != nil || reads != 0 {
		t.Fatal("progress polling generated output.read audit", err)
	}
	for id, want := range map[idgen.ID]string{41: "waiting", 42: "pending"} {
		var got string
		if err := f.db.QueryRow("SELECT status FROM ai_execution_notifications WHERE execution_id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatalf("progress polling acknowledged notification %v: status=%s err=%v", id, got, err)
		}
	}
	f.job.mu.Lock()
	background, active := f.job.background, f.job.active
	f.job.mu.Unlock()
	if background || !active || f.job.ctx.Err() != nil {
		t.Fatal("progress polling changed foreground ownership or cancelled execution")
	}
	select {
	case <-completions:
		t.Fatal("progress polling delivered a completion notification")
	default:
	}
}

func TestExecutionProgressAuthorization(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx := context.Background()
	other, password, err := f.audit.CreateUser(ctx, "progress-other-user")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := f.audit.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ExecutionProgress(ctx, other, otherToken, 8); err == nil {
		t.Fatal("another user could read the owner's conversation")
	}
	_, newToken, err := f.audit.Authenticate(ctx, f.actor.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	if views, err := f.service.ExecutionProgress(ctx, f.actor, newToken, 8); err == nil && len(views) != 0 {
		t.Fatal("another login inherited the original login's execution output")
	}
	if views, err := f.service.ExecutionProgress(ctx, f.actor, f.token, 9); err == nil && len(views) != 0 {
		t.Fatal("another conversation inherited execution output")
	}
	if err := f.service.CheckBackgroundExecution(ctx, f.actor, f.token, 8, 42); err != nil {
		t.Fatal("authorized completion was rejected", err)
	}
	if err := f.service.CheckBackgroundExecution(ctx, f.actor, newToken, 8, 42); err == nil {
		t.Fatal("another login inherited the completion")
	}
	if err := f.service.CheckBackgroundExecution(ctx, f.actor, f.token, 9, 42); err == nil {
		t.Fatal("another conversation inherited the completion")
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE host_id=7 AND user_id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if views, err := f.service.ExecutionProgress(ctx, f.actor, f.token, 8); err != nil || len(views) != 0 {
		t.Fatal("revoked resource was not omitted from execution progress", err)
	}
	if err := f.service.CheckBackgroundExecution(ctx, f.actor, f.token, 8, 42); err == nil {
		t.Fatal("revoked resource still authorized a completion notification")
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES(7,$1,true)", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.audit.RevokeSession(ctx, f.token); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ExecutionProgress(ctx, f.actor, f.token, 8); err == nil {
		t.Fatal("revoked original login still allowed execution output")
	}
}

func TestExecutionProgressPreservesAndBoundsOutput(t *testing.T) {
	f := newExecutionProgressFixture(t)
	stdout := "TOKEN=fixture-pagination\n" + strings.Repeat("ordinary output line\n", 20000)
	f.job.mu.Lock()
	f.job.result.Stdout = stdout
	f.job.mu.Unlock()
	terminal, err := json.Marshal(map[string]any{
		"execution_id": idgen.ID(42), "running": false, "status": "completed",
		"result": execution.Result{ExitCode: 0, OutcomeKnown: true, StatePreserved: true, Stdout: stdout},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE execution_operations SET encrypted_result=$1 WHERE id=42", f.vault.Seal("execution-result:42", terminal)); err != nil {
		t.Fatal(err)
	}
	views, err := f.service.ExecutionProgress(context.Background(), f.actor, f.token, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 {
		t.Fatal("missing running or retained terminal output")
	}
	for _, view := range views {
		if !json.Valid(view.Result) || len(view.Result) > 48*1024 || !strings.Contains(string(view.Result), "fixture-pagination") {
			t.Fatalf("unsafe or unbounded execution %v output: bytes=%d", view.ExecutionID, len(view.Result))
		}
		if strings.Contains(string(view.Result), "[REDACTED]") || !strings.Contains(string(view.Result), "truncated") {
			t.Fatalf("execution %v altered output or lost the truncation marker", view.ExecutionID)
		}
	}
}

func TestCancelBackgroundShellScopesSignalAndProgress(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx := context.Background()

	// Foreground calls retain their own controls.
	if err := f.service.CancelBackgroundShell(ctx, f.actor, f.token, 8, f.job.id); err == nil {
		t.Fatal("single background stop admitted a foreground execution")
	}
	other := backgroundJob()
	t.Cleanup(other.cancel)
	other.id, other.actor, other.token, other.binding = 43, *f.actor, f.token, f.job.binding
	other.background = true
	f.service.mu.Lock()
	f.service.jobs[other.id] = other
	f.service.mu.Unlock()

	startedAt := time.Now().UTC()
	f.job.mu.Lock()
	f.job.background = true
	f.job.startedAt = startedAt
	f.job.request.Description = "TOKEN=fixture-page and " + f.job.request.Command
	f.job.mu.Unlock()
	views, err := f.service.ExecutionProgress(ctx, f.actor, f.token, 8)
	if err != nil {
		t.Fatal(err)
	}
	var active *ExecutionBackgroundTask
	for _, view := range views {
		if view.ExecutionID == f.job.id {
			active = view.BackgroundTask
		}
		if view.ExecutionID == 42 && view.BackgroundTask != nil {
			t.Fatal("retained terminal execution appeared as an active background task")
		}
	}
	if active == nil || !active.StartedAt.Equal(startedAt) ||
		active.Summary != f.job.request.Description {
		t.Fatalf("background task projection changed time or summary: %+v", active)
	}

	_, otherLogin, err := f.audit.Authenticate(ctx, f.actor.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	current, err := f.service.BackgroundExecutions(ctx, f.actor, f.token, 8)
	if err != nil || len(current) != 2 || current[0].ExecutionID != f.job.id ||
		current[0].Description != active.Summary {
		t.Fatal("current model snapshot must contain exactly the authorized jobs", err)
	}
	for _, scope := range []struct {
		token        string
		conversation idgen.ID
	}{
		{otherLogin, 8},
		{f.token, 9},
	} {
		if views, err := f.service.BackgroundExecutions(ctx, f.actor, scope.token, scope.conversation); err != nil || len(views) != 0 {
			t.Fatal("model snapshot crossed its login or conversation scope", err)
		}
	}
	if err := f.service.CancelBackgroundShell(ctx, f.actor, otherLogin, 8, f.job.id); err == nil {
		t.Fatal("different login was allowed to stop the task")
	}
	if err := f.service.CancelBackgroundShell(ctx, f.actor, f.token, 9, f.job.id); err == nil {
		t.Fatal("different conversation was allowed to stop the task")
	}
	if f.job.ctx.Err() != nil || other.ctx.Err() != nil {
		t.Fatal("denied requests stopped a job")
	}

	if err := f.service.CancelBackgroundShell(ctx, f.actor, f.token, 8, f.job.id); err != nil {
		t.Fatal(err)
	}
	if f.job.ctx.Err() == nil || other.ctx.Err() != nil || f.job.snapshot().Status != "running" {
		t.Fatal("request must signal exactly one job and leave confirmation to the worker")
	}
}

func TestShellDeadlinePreservesConfirmedAndUnknownOutcomes(t *testing.T) {
	for _, test := range []struct {
		name      string
		result    execution.Result
		cancelled bool
		status    string
		code      string
	}{
		{"confirmed cancellation", execution.Result{StatePreserved: true}, true, "failed", "execution_timed_out"},
		{"lost confirmation", execution.Result{ExitCode: -1}, false, "unknown", "execution_timeout_unconfirmed"},
		{"natural exit", execution.Result{OutcomeKnown: true, StatePreserved: true}, false, "completed", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newExecutionProgressFixture(t)
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			f.job.ctx = ctx
			f.service.finishShellExecution(f.job, test.result, test.cancelled, nil)

			views, err := f.service.ExecutionProgress(context.Background(), f.actor, f.token, 8)
			if err != nil {
				t.Fatal(err)
			}
			for _, view := range views {
				if view.ExecutionID != f.job.id {
					continue
				}
				var result struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(view.Result, &result); err != nil {
					t.Fatal(err)
				}
				if view.Status != test.status || result.Code != test.code {
					t.Fatalf("got status=%q code=%q, want status=%q code=%q", view.Status, result.Code, test.status, test.code)
				}
				return
			}
			t.Fatal("terminal result missing from the execution observer")
		})
	}
}

func TestShellStopSourceAndOutcomeAreIndependent(t *testing.T) {
	for _, test := range []struct {
		name, source, status string
		result               execution.Result
		cancelled            bool
	}{
		{"user single stop confirmed", "user", "cancelled", execution.Result{StatePreserved: true}, true},
		{"user stop pending eventually unknown", "user", "unknown", execution.Result{ExitCode: -1}, false},
		{"user stop races natural exit", "user", "completed", execution.Result{StatePreserved: true, OutcomeKnown: true}, false},
		{"user stop all", "user", "cancelled", execution.Result{StatePreserved: true}, true},
		{"model cancellation", "model", "cancelled", execution.Result{StatePreserved: true}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newExecutionProgressFixture(t)
			ctx := context.Background()
			f.job.background = test.name != "user stop all"
			delivered := make(chan BackgroundExecutionView, 1)
			f.service.WithCompletionHandler(func(_ *auth.User, _ string, _ idgen.ID, view BackgroundExecutionView) {
				delivered <- view
			})
			var err error
			switch test.name {
			case "model cancellation":
				outcome, cancelErr := f.service.executionOutput(ctx, f.actor, f.token, 8, ExecutionRequest{ExecutionID: f.job.id}, true)
				if cancelErr != nil || !strings.Contains(string(outcome.Data), `"stop_requested_by":"model"`) {
					t.Fatalf("model request result lost its source: %s %v", outcome.Data, cancelErr)
				}
			case "user stop all":
				err = f.service.CancelConversationExecutions(ctx, f.actor, f.token, 8)
			default:
				err = f.service.CancelBackgroundShell(ctx, f.actor, f.token, 8, f.job.id)
			}
			if err != nil || f.job.ctx.Err() == nil {
				t.Fatal("stop did not signal the original execution", err)
			}
			notices, err := f.service.UserShellStopNotices(ctx, f.actor, f.token, 8)
			if err != nil {
				t.Fatal(err)
			}
			if test.source == "user" {
				if len(notices) != 1 || notices[0].Status != "running" {
					t.Fatalf("pending cancellation claimed a terminal result: %+v", notices)
				}
				if err := f.service.AcknowledgeUserShellStopNotices(ctx, notices); err != nil {
					t.Fatal(err)
				}
			} else if len(notices) != 0 {
				t.Fatal("a model cancellation was attributed to the interface")
			}
			f.service.finishShellExecution(f.job, test.result, test.cancelled, nil)
			outcome, err := f.service.executionOutput(ctx, f.actor, f.token, 8, ExecutionRequest{ExecutionID: f.job.id}, false)
			if err != nil {
				t.Fatal(err)
			}
			var data struct {
				Status    string `json:"status"`
				Source    string `json:"stop_requested_by"`
				Cancelled bool   `json:"cancelled"`
			}
			if err := json.Unmarshal(outcome.Data, &data); err != nil {
				t.Fatal(err)
			}
			if data.Status != test.status || data.Source != test.source || data.Cancelled != test.cancelled {
				t.Fatalf("read by ID returned incorrect stop facts: %+v", data)
			}
			if test.source == "user" {
				if !f.job.suppressCompletion {
					t.Fatal("user stop left the completion handler eligible")
				}
				next, err := f.service.UserShellStopNotices(ctx, f.actor, f.token, 8)
				if err != nil || len(next) != 1 || next[0].Status != test.status {
					t.Fatalf("terminal transition not eligible after pending delivery: %+v %v", next, err)
				}
				if err := f.service.AcknowledgeUserShellStopNotices(ctx, next); err != nil {
					t.Fatal(err)
				}
				if remaining, err := f.service.UserShellStopNotices(ctx, f.actor, f.token, 8); err != nil || len(remaining) != 0 {
					t.Fatalf("already delivered stop repeated: %+v %v", remaining, err)
				}
				var notification string
				if err := f.db.QueryRow("SELECT status FROM ai_execution_notifications WHERE execution_id=41").Scan(&notification); err != nil || notification != "cancelled" {
					t.Fatal("user stop did not durably suppress completion", err)
				}
			} else {
				select {
				case <-delivered:
				case <-time.After(time.Second):
					t.Fatal("model cancellation lost its existing completion callback")
				}
			}
		})
	}
}

func TestLegacyShellOutputKeepsOriginalMaskOnReplay(t *testing.T) {
	f := executionProgressFixtureForVersion(t, 0)
	raw := []byte(`{"status":"completed","result":{"stdout":"TOKEN=legacy-fixture\nordinary text","stderr":"password=legacy-fixture"}}`)
	if _, err := f.db.Exec("UPDATE execution_operations SET encrypted_result=$1 WHERE id=42", f.vault.Seal("execution-result:42", raw)); err != nil {
		t.Fatal(err)
	}
	check := func(data json.RawMessage) {
		t.Helper()
		if strings.Contains(string(data), "legacy-fixture") || !strings.Contains(string(data), "[REDACTED]") || !strings.Contains(string(data), "ordinary text") {
			t.Fatal("legacy replay changed visibility")
		}
	}
	out, err := f.service.executionOutput(t.Context(), f.actor, f.token, 8, ExecutionRequest{ExecutionID: 42}, false)
	if err != nil {
		t.Fatal(err)
	}
	check(out.Data)
	views, err := f.service.ExecutionProgress(t.Context(), f.actor, f.token, 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		if view.ExecutionID == 42 {
			check(view.Result)
			return
		}
	}
	t.Fatal("missing retained progress")
}
