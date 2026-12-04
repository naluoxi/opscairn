package operation_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionIndependentQueryUsesReadOnlyConnection(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`CREATE FUNCTION query_effect() RETURNS integer LANGUAGE plpgsql AS $$ BEGIN UPDATE review_probe SET value=99 WHERE id=1; RETURN 99; END $$; CREATE VIEW query_effect_view AS SELECT query_effect() AS value`); err != nil {
		t.Fatal(err)
	}
	for _, action := range []struct{ name, sql string }{{"begin_transaction", ""}, {"execute_sql", "UPDATE review_probe SET value=7 WHERE id=1"}} {
		outcome, err := f.execute(ctx, action.name, operation.ExecutionRequest{SessionID: f.session, SQL: action.sql}, nil)
		if err != nil || outcome.Failed {
			t.Fatalf("execute setup: %s %s %v", action.name, outcome.Data, err)
		}
	}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT value FROM review_probe WHERE id=1"}, func(view operation.ApprovalView) error {
			if view.Decision != "allowed" || view.ReviewStatus != "" {
				t.Errorf("independent query unexpectedly requested approval: %+v", view)
			}
			return nil
		})
		if err != nil || outcome.Failed {
			t.Fatal("query", string(outcome.Data), err)
		}
		var result struct {
			ReadOnly bool `json:"read_only"`
			Isolated bool `json:"isolated"`
			Result   struct {
				Rows [][]any `json:"rows"`
			} `json:"result"`
		}
		if err := json.Unmarshal(outcome.Data, &result); err != nil || !result.ReadOnly || !result.Isolated || len(result.Result.Rows) != 1 || result.Result.Rows[0][0] != "0" {
			t.Fatal("query saw uncommitted data or missing isolation flags", string(outcome.Data), err)
		}
	}
	blocked, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT value FROM query_effect_view"}, nil)
	if err != nil || !blocked.Failed {
		t.Fatal("write function was not rejected", string(blocked.Data), err)
	}
	var unchanged int
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&unchanged); err != nil || unchanged != 0 {
		t.Fatal("persistent write escaped read-only transaction", unchanged, err)
	}
	rollback, err := f.execute(ctx, "rollback_transaction", operation.ExecutionRequest{SessionID: f.session}, nil)
	if err != nil || rollback.Failed {
		t.Fatal("query damaged execute transaction", string(rollback.Data), err)
	}
	var active int
	if err := f.db.QueryRow(`SELECT count(*) FROM execution_sessions s WHERE s.conversation_id=$1 AND s.id<>$2 AND s.state<>'closed'`, f.conversation, f.session).Scan(&active); err != nil || active != 0 {
		t.Fatal("one-shot query session leaked", active, err)
	}
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=3 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	_, err = f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT 1"}, nil)
	if operation.ExecutionErrorCode(err) != "unsupported_execution_action" {
		t.Fatal("old conversation could dispatch undeclared query", err)
	}
}
