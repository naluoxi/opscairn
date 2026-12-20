package api

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/proto/execution"
)

func TestIdleReviewDoesNotBlockExecution(t *testing.T) {
	app := newExecutionApp(t, false)
	ctx := t.Context()
	actor, err := app.fixture.auth.ResolveSession(ctx, app.token)
	if err != nil {
		t.Fatal(err)
	}
	var conversation aichat.Conversation
	if err := json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &conversation); err != nil {
		t.Fatal(err)
	}
	if err := app.execution.SetMode(ctx, actor, app.token, conversation.ID, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(operation.ExecutionRequest{
		Transport: "agent", HostID: app.host, CWD: app.directory, Command: "cd child",
		Description: "Enter child directory", Reason: "Verify session continuity",
	})
	out, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", raw, nil)
	type shellResult struct {
		Session operation.ExecutionSessionView `json:"session"`
		Result  execution.Result               `json:"result"`
	}
	var first shellResult
	if err != nil || out.Failed || json.Unmarshal(out.Data, &first) != nil || first.Session.ID == 0 {
		t.Fatalf("open: %s %v", out.Data, err)
	}
	follow, _ := json.Marshal(operation.ExecutionRequest{
		SessionID: first.Session.ID, Command: "pwd -P",
		Description: "Check working directory", Reason: "Verify session continuity",
	})
	for _, revoke := range []bool{false, true} {
		tx, err := app.fixture.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "LOCK TABLE host_grants IN ACCESS EXCLUSIVE MODE"); err != nil {
			t.Fatal(err)
		}
		// Hold the idle review and the command's own authorization at the same
		// boundary. Neither should be able to decide before the grant commits.
		waiters := func() int {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks
WHERE relation='host_grants'::regclass AND mode='AccessShareLock' AND NOT granted`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		waitTerminal(t, func() bool { return waiters() == 1 })
		done := make(chan struct{})
		var next operation.ExecutionOutcome
		var execErr error
		go func() {
			next, execErr = app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", follow, nil)
			close(done)
		}()
		waitTerminal(t, func() bool {
			select {
			case <-done:
				t.Fatalf("follow-up returned during review: %v", execErr)
			default:
			}
			return waiters() == 2
		})
		if revoke {
			if _, err := tx.ExecContext(ctx, "UPDATE host_grants SET agent_terminal=false WHERE user_id=$1 AND host_id=$2", actor.ID, app.host); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		<-done
		if revoke {
			if !errors.Is(execErr, authz.ErrDenied) {
				t.Fatalf("revoked follow-up: %v", execErr)
			}
			continue
		}
		var got shellResult
		if execErr != nil || next.Failed || json.Unmarshal(next.Data, &got) != nil ||
			got.Session.ID != first.Session.ID || got.Result.Sequence != first.Result.Sequence+1 ||
			strings.TrimSpace(got.Result.Stdout) != filepath.Join(app.directory, "child") {
			t.Fatalf("authorized follow-up: %s %v", next.Data, execErr)
		}
	}
}

func TestExecutionSessionRetiresOnRevocation(t *testing.T) {
	app := newExecutionApp(t, false)
	ctx := context.Background()
	actor, err := app.fixture.auth.ResolveSession(ctx, app.token)
	if err != nil {
		t.Fatal(err)
	}
	var conversation aichat.Conversation
	if json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &conversation) != nil {
		t.Fatal("invalid conversation")
	}
	if err := app.execution.SetMode(ctx, actor, app.token, conversation.ID, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	var host idgen.ID
	if err := app.fixture.db.QueryRow("SELECT host_id FROM agents WHERE id=$1", app.fixture.agentID).Scan(&host); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(operation.ExecutionRequest{Transport: "agent", HostID: host, CWD: app.directory, Command: "pwd", Description: "Check the directory of the revocation test session", Reason: "Verify that revocation retires the original session"})
	outcome, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", raw, nil)
	if err != nil || outcome.Failed {
		t.Fatalf("open: %s %v", outcome.Data, err)
	}
	var result struct {
		Session operation.ExecutionSessionView `json:"session"`
	}
	if json.Unmarshal(outcome.Data, &result) != nil {
		t.Fatal("invalid session response")
	}
	if _, err := app.fixture.db.Exec("UPDATE host_grants SET agent_terminal=false WHERE user_id=$1 AND host_id=$2", actor.ID, host); err != nil {
		t.Fatal(err)
	}
	if _, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", raw, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("view-only host allowed a new Agent shell", err)
	}
	read, _ := json.Marshal(operation.ExecutionRequest{
		HostID: host, CWD: app.directory, Path: filepath.Join(app.directory, "preserve-me"),
		Description: "Read the test file", Reason: "Check Agent file permissions",
	})
	if _, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "read_file", read, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("view-only host allowed an Agent file read", err)
	}
	waitTerminal(t, func() bool {
		var state string
		err := app.fixture.db.QueryRow("SELECT state FROM execution_sessions WHERE id=$1", result.Session.ID).Scan(&state)
		return err == nil && state == "closed"
	})
	raw, _ = json.Marshal(operation.ExecutionRequest{SessionID: result.Session.ID, Command: "pwd", Description: "Check the revoked session", Reason: "Verify that the retired session cannot execute again"})
	if _, err := app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, "execute_shell", raw, nil); err == nil {
		t.Fatal("revoked execution session remained callable")
	}
}
