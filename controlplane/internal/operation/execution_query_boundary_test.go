package operation_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionIndependentQueryOrderRollup(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	const statement = `WITH orders(id,ordered_on) AS (VALUES (1, DATE '2026-12-01')), items(order_id,quantity) AS (VALUES (1,4),(1,5))
 SELECT o.id, COUNT(i.order_id), COALESCE(SUM(i.quantity),0)
 FROM orders o LEFT JOIN items i ON i.order_id=o.id
 WHERE o.ordered_on BETWEEN DATE '2026-11-24' AND DATE '2026-12-01'
 GROUP BY o.id ORDER BY o.id`
	outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: statement}, nil)
	var result struct{ Result struct{ Rows [][]string } }
	if err != nil || outcome.Failed || json.Unmarshal(outcome.Data, &result) != nil || len(result.Result.Rows) != 1 || len(result.Result.Rows[0]) != 3 || result.Result.Rows[0][2] != "9" {
		t.Fatal("order rollup", string(outcome.Data), err)
	}
}

func TestExecutionIndependentQueryClosesOneShotAfterAdmissionFailure(t *testing.T) {
	for _, scenario := range []string{"cancelled", "revoked", "configuration_changed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newApprovalReviewFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", f.conversation); err != nil {
				t.Fatal(err)
			}
			var prepared operation.ApprovalView
			outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT 1/0"}, func(view operation.ApprovalView) error {
				prepared = view
				switch scenario {
				case "cancelled":
					cancel()
					return ctx.Err()
				case "revoked":
					_, err := f.db.Exec("DELETE FROM database_grants WHERE user_id=$1 AND connection_id=$2", f.actor.ID, f.database)
					return err
				case "configuration_changed":
					_, err := f.db.Exec("UPDATE database_connections SET version=version+1 WHERE id=$1", f.database)
					return err
				}
				return nil
			})
			if prepared.ID == 0 {
				t.Fatal("query was not prepared")
			}
			var status, sessionState string
			var started sql.NullTime
			if queryErr := f.db.QueryRow(`SELECT o.status,o.started_at,s.state
FROM execution_operations o JOIN execution_sessions s ON s.id=o.execution_session_id WHERE o.id=$1`, prepared.ID).Scan(&status, &started, &sessionState); queryErr != nil {
				t.Fatal(queryErr)
			}
			if sessionState != "closed" {
				t.Fatal("one-shot query retained an active session", sessionState)
			}
			if scenario == "configuration_changed" {
				var result struct {
					Code string `json:"code"`
				}
				if err != nil || !outcome.Failed || json.Unmarshal(outcome.Data, &result) != nil || result.Code != "database_connection_changed" || status != "failed" {
					t.Fatalf("query ignored sealed target version: status=%s result=%s err=%v", status, outcome.Data, err)
				}
			} else {
				if err == nil || status != "cancelled" || started.Valid {
					t.Fatalf("cancelled/revoked query reached dispatch: status=%s started=%v err=%v", status, started.Valid, err)
				}
				if scenario == "cancelled" && !errors.Is(err, context.Canceled) {
					t.Fatal("query cancellation was lost", err)
				}
			}
		})
	}
}
