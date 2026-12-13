package operation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionInheritedReadOnlyQueryAndSessionContextVersions(t *testing.T) {
	for _, version := range []int{4, 5, 6, 7, 8, 9} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := newApprovalReviewFixture(t)
			ctx := context.Background()
			if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=$2 WHERE id=$1", f.conversation, version); err != nil {
				t.Fatal(err)
			}
			request := operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT value FROM review_probe WHERE id=1", Description: "Read the isolated probe value", Reason: "Verify the inherited read-only query contract"}
			outcome, err := f.execute(ctx, "query_sql", request, nil)
			if err != nil || outcome.Failed {
				t.Fatal("supported version lost its inherited query tool", string(outcome.Data), err)
			}
			var result struct {
				ReadOnly bool `json:"read_only"`
				Isolated bool `json:"isolated"`
				Result   struct {
					Rows [][]any `json:"rows"`
				} `json:"result"`
			}
			if err := json.Unmarshal(outcome.Data, &result); err != nil || !result.ReadOnly || !result.Isolated || len(result.Result.Rows) != 1 || result.Result.Rows[0][0] != "0" {
				t.Fatal("supported query lost its physical read-only isolation", string(outcome.Data), err)
			}
			readCommitted, writable := "read committed", false
			readOperationDatabaseContext(t, ctx, f, "idle", &readCommitted, &writable)
			for _, version := range []int{0, 2, 3, 10} {
				if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=$2 WHERE id=$1", f.conversation, version); err != nil {
					t.Fatal(err)
				}
				for _, action := range []string{"query_sql", "get_database_session_context"} {
					_, err := f.execute(ctx, action, request, nil)
					if operation.ExecutionErrorCode(err) != "unsupported_execution_action" {
						t.Fatal("undeclared tool version was allowed", version, action, err)
					}
				}
			}
		})
	}
}

func TestExecutionV9ReadOnlyToolsKeepCurrentAuthorization(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=9 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	query := operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT count(*), 'TOKEN=fixture' AS password FROM pg_catalog.pg_proc", Description: "Read the catalog", Reason: "Verify TOKEN=fixture"}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		outcome, err := f.execute(ctx, "query_sql", query, func(view operation.ApprovalView) error {
			if view.Decision != "allowed" || view.ReviewStatus != "" {
				t.Errorf("read-only query changed approval contract: %+v", view)
			}
			return nil
		})
		if err != nil || outcome.Failed {
			t.Fatalf("query in %s: %s %v", mode, outcome.Data, err)
		}
		var data struct {
			Result struct {
				Rows [][]string `json:"rows"`
			} `json:"result"`
		}
		if err := json.Unmarshal(outcome.Data, &data); err != nil || len(data.Result.Rows) != 1 || len(data.Result.Rows[0]) != 2 || data.Result.Rows[0][1] != "TOKEN=fixture" {
			t.Fatalf("query in %s changed the business value: %s", mode, outcome.Data)
		}
		readCommitted, writable := "read committed", false
		readOperationDatabaseContext(t, ctx, f, "idle", &readCommitted, &writable)
	}
	if _, err := f.db.Exec("DELETE FROM database_grants WHERE user_id=$1 AND connection_id=$2", f.actor.ID, f.database); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		action  string
		request operation.ExecutionRequest
	}{{"query_sql", query}, {"get_database_session_context", operation.ExecutionRequest{SessionID: f.session}}} {
		if _, err := f.execute(ctx, call.action, call.request, nil); err == nil || err != authz.ErrDenied && err != authz.ErrNotFound {
			t.Fatalf("V9 bypassed revoked database access for %s: %v", call.action, err)
		}
	}
}
