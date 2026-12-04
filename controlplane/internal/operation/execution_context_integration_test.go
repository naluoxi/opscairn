package operation_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

type operationDatabaseContext struct {
	Session          operation.ExecutionSessionView `json:"session"`
	TransactionState string                         `json:"transaction_state"`
	IsolationLevel   *string                        `json:"isolation_level"`
	ReadOnly         *bool                          `json:"read_only"`
	ObservedAt       time.Time                      `json:"observed_at"`
}

func readOperationDatabaseContext(t *testing.T, ctx context.Context, f *approvalReviewFixture, transaction string, isolation *string, readOnly *bool) operationDatabaseContext {
	t.Helper()
	outcome, err := f.execute(ctx, "get_database_session_context", operation.ExecutionRequest{SessionID: f.session}, func(view operation.ApprovalView) error {
		if view.Decision != "allowed" || view.ReviewStatus != "" || view.Mandatory {
			t.Errorf("context observation requested approval: %+v", view)
		}
		return nil
	})
	var result operationDatabaseContext
	if err != nil || outcome.Failed || outcome.Stop || json.Unmarshal(outcome.Data, &result) != nil {
		t.Fatalf("observe execution context: %s %v", outcome.Data, err)
	}
	if result.Session.ID != f.session || result.Session.Transport != "database" || result.Session.State != "active" || result.TransactionState != transaction || result.ObservedAt.IsZero() {
		t.Fatalf("context did not describe the owned execution session: %s", outcome.Data)
	}
	if (isolation == nil) != (result.IsolationLevel == nil) || isolation != nil && *isolation != *result.IsolationLevel ||
		(readOnly == nil) != (result.ReadOnly == nil) || readOnly != nil && *readOnly != *result.ReadOnly {
		t.Fatalf("context fabricated or lost transaction settings: %s", outcome.Data)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(outcome.Data, &fields); err != nil {
		t.Fatal(err)
	}
	for name, unknown := range map[string]bool{"isolation_level": isolation == nil, "read_only": readOnly == nil} {
		value, present := fields[name]
		if !present || unknown && string(value) != "null" {
			t.Fatalf("unknown field %s must be explicitly null: %s", name, outcome.Data)
		}
	}
	if len(outcome.Refs) != 1 || outcome.Refs[0] != (operation.ResourceRef{Kind: "database", ID: f.database}) {
		t.Fatalf("context lost its database resource reference: %+v", outcome.Refs)
	}
	return result
}

func TestExecutionDatabaseContextPreservesPhysicalTransaction(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	readCommitted, serializable := "read committed", "serializable"
	writable, readOnly := false, true
	readOperationDatabaseContext(t, ctx, f, "idle", &readCommitted, &writable)
	begun, err := f.execute(ctx, "begin_transaction", operation.ExecutionRequest{SessionID: f.session}, nil)
	if err != nil || begun.Failed {
		t.Fatal("begin execution transaction", string(begun.Data), err)
	}
	readOperationDatabaseContext(t, ctx, f, "in_transaction", &readCommitted, &writable)
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	approvals := 0
	approve := func(view operation.ApprovalView) error {
		if view.Decision == "pending" {
			approvals++
			if view.SessionID != f.session || view.Request.SessionID != f.session || view.ReviewStatus != "" {
				t.Errorf("manual approval lost the exact execution session: %+v", view)
			}
		}
		return f.approve(ctx, view)
	}
	executeSQL := func(statement, wantCode string) {
		t.Helper()
		prior := approvals
		outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: statement}, func(view operation.ApprovalView) error {
			if view.Request.SQL != statement {
				t.Errorf("manual approval changed SQL: got %q want %q", view.Request.SQL, statement)
			}
			return approve(view)
		})
		wantedApprovals := 1
		if wantCode == "execution_failed" {
			wantedApprovals = 0
		}
		if err != nil || outcome.Stop || outcome.Failed != (wantCode != "") || approvals != prior+wantedApprovals {
			t.Fatalf("manually approved SQL %q: %s approvals=%d err=%v", statement, outcome.Data, approvals-prior, err)
		}
		if wantCode != "" {
			var diagnostic struct {
				Code string `json:"code"`
			}
			if json.Unmarshal(outcome.Data, &diagnostic) != nil || diagnostic.Code != wantCode {
				t.Fatalf("SQL did not return the expected failure %s: %s", wantCode, outcome.Data)
			}
		}
	}
	// This also proves that the earlier context read did not take the first SQL
	// snapshot, which would prevent changing the transaction isolation level.
	executeSQL("SET TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY", "")
	readOperationDatabaseContext(t, ctx, f, "in_transaction", &serializable, &readOnly)
	executeSQL("SELECT 1/0", "22012")
	readOperationDatabaseContext(t, ctx, f, "failed", nil, nil)
	readOperationDatabaseContext(t, ctx, f, "failed", nil, nil)
	// The failed-session guard must still block additional SQL. Repeated context
	// reads must observe the original failed wire state until explicit rollback.
	executeSQL("SELECT 1", "execution_failed")
	readOperationDatabaseContext(t, ctx, f, "failed", nil, nil)
	rolledBack, err := f.execute(ctx, "rollback_transaction", operation.ExecutionRequest{SessionID: f.session}, approve)
	if err != nil || rolledBack.Failed || approvals != 3 {
		t.Fatal("approved rollback failed", string(rolledBack.Data), approvals, err)
	}
	readOperationDatabaseContext(t, ctx, f, "idle", &readCommitted, &writable)
	if f.reviewer.calls.Load() != 0 {
		t.Fatal("context observation or explicitly manual SQL invoked the review model")
	}
}

func TestExecutionDatabaseContextRejectsForeignSessionsAndOldVersions(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	var model idgen.ID
	if err := f.db.QueryRow("SELECT model_id FROM ai_conversations WHERE id=$1", f.conversation).Scan(&model); err != nil {
		t.Fatal(err)
	}
	conversation, err := f.reviewer.Service.Create(ctx, f.actor, model)
	if err != nil {
		t.Fatal(err)
	}
	other := *f
	other.conversation, other.turn = conversation.ID, f.ids.NewID()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", other.conversation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE ai_turns SET status='completed' WHERE id=$1", f.turn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status)
VALUES($1,$2,$3,'Observe the owned database execution context.','running')`, other.turn, other.conversation, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.execution.SetMode(ctx, f.actor, f.token, other.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	opened, err := other.execute(ctx, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database}, nil)
	var payload struct {
		Session operation.ExecutionSessionView `json:"session"`
	}
	if err != nil || opened.Failed || json.Unmarshal(opened.Data, &payload) != nil || payload.Session.ID == 0 {
		t.Fatal("open other conversation execution session", string(opened.Data), err)
	}
	other.session = payload.Session.ID
	for _, item := range []struct {
		caller  *approvalReviewFixture
		session idgen.ID
	}{
		{f, other.session},
		{&other, f.session},
		{f, f.ids.NewID()},
	} {
		// Each call belongs to its own active conversation turn; the production
		// schema permits only one running turn for this user at a time.
		if _, err := f.db.Exec("UPDATE ai_turns SET status='completed' WHERE user_id=$1 AND status='running'", f.actor.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.Exec("UPDATE ai_turns SET status='running' WHERE id=$1", item.caller.turn); err != nil {
			t.Fatal(err)
		}
		if _, err := item.caller.execute(ctx, "get_database_session_context", operation.ExecutionRequest{SessionID: item.session}, nil); !errors.Is(err, authz.ErrNotFound) {
			t.Fatal("context accepted a foreign or unknown execution session", item.session, err)
		}
	}
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=3 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.execute(ctx, "get_database_session_context", operation.ExecutionRequest{SessionID: f.session}, nil); operation.ExecutionErrorCode(err) != "unsupported_execution_action" {
		t.Fatal("V3 conversation dispatched an undeclared context tool", err)
	}
}
