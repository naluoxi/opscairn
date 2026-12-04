package operation_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionFullNativeSQLUsesOriginalAccountWithoutReviewer(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	f.reviewer.apply = func(context.Context, operation.ReviewInput) (operation.ReviewResult, error) {
		return operation.ReviewResult{}, errors.New("Full must not call Reviewer")
	}
	execute := func(statement string) operation.ExecutionOutcome {
		t.Helper()
		outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: statement}, func(view operation.ApprovalView) error {
			if view.Decision != "allowed" || view.Mandatory || view.Review != nil || view.ReviewStatus != "" {
				t.Errorf("Full acquired content approval: %+v", view)
			}
			return nil
		})
		if err != nil || outcome.Failed {
			t.Fatalf("Full SQL failed: %v %s", err, outcome.Data)
		}
		return outcome
	}
	execute(`CREATE TEMP TABLE full_sql_effects(value integer);
CREATE FUNCTION pg_temp.full_sql_effect() RETURNS integer LANGUAGE plpgsql AS $$
BEGIN INSERT INTO full_sql_effects VALUES(7); RETURN 7; END $$`)
	execute("SELECT pg_temp.full_sql_effect()")
	result := execute("SELECT count(*) FROM full_sql_effects")
	var rows struct {
		Result struct {
			Rows [][]any `json:"rows"`
		} `json:"result"`
	}
	if json.Unmarshal(result.Data, &rows) != nil || len(rows.Result.Rows) != 1 || rows.Result.Rows[0][0] != "1" {
		t.Fatalf("Full SELECT function was blocked or executed repeatedly: %s", result.Data)
	}
	if f.reviewer.calls.Load() != 0 {
		t.Fatal("Full called Reviewer", f.reviewer.calls.Load())
	}
	// Revoking the saved connection remains authoritative even in Full.
	if _, err := f.db.Exec("DELETE FROM database_grants WHERE user_id=$1 AND connection_id=$2", f.actor.ID, f.database); err != nil {
		t.Fatal(err)
	}
	if _, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "SELECT 1"}, nil); err == nil {
		t.Fatal("Full bypassed the saved database resource ACL")
	}
}

func TestExecutionFullSQLModeChangeInvalidatesPreparedRequest(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=9 WHERE id=1"}, func(view operation.ApprovalView) error {
		if view.Decision != "allowed" || view.Review != nil {
			t.Errorf("Full did not prepare the exact request directly: %+v", view)
		}
		return f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false)
	})
	if !errors.Is(err, operation.ErrExecution) {
		t.Fatal("mode change did not invalidate the prepared Full request", err)
	}
	var value int
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 0 {
		t.Fatal("invalidated Full request reached the database", value, err)
	}
	if f.reviewer.calls.Load() != 0 {
		t.Fatal("Full unexpectedly invoked Reviewer")
	}
}

func TestFrozenTurnKeepsHumanApprovalAfterSwitchToFull(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE ai_turns t SET execution_mode=c.execution_mode,execution_mode_version=c.execution_policy_version
FROM ai_conversations c WHERE t.id=$1 AND c.id=t.conversation_id`, f.turn); err != nil {
		t.Fatal(err)
	}
	var decisions int
	request := operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=value+1 WHERE id=1"}
	for range 2 {
		outcome, err := f.execute(ctx, "execute_sql", request, func(view operation.ApprovalView) error {
			if view.Mode != operation.RequestApproval || view.Decision != "pending" {
				t.Fatalf("original turn changed its approval route: %+v", view)
			}
			decisions++
			if decisions == 1 {
				if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
					return err
				}
			}
			return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, true)
		})
		if err != nil || outcome.Failed {
			t.Fatalf("original approval was lost: %s %v", outcome.Data, err)
		}
	}
	var value int
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 2 || decisions != 2 {
		t.Fatal("wrong SQL effects or number of decisions", value, decisions, err)
	}
}
