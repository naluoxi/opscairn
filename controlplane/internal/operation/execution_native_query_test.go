package operation_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionNativeQueriesKeepThreeModeBoundary(t *testing.T) {
	if os.Getenv("OPSCAIRN_NATIVE_DATABASE_CT161") != "1" {
		t.Skip("dedicated CT161 native query targets not selected")
	}
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct {
		engine, file string
		port         int
	}{
		{"mysql", "/var/lib/opscairn-mysql-test/test-private.json", 3308},
		{"mysql", "/var/lib/opscairn-mysql57-test/test-private.json", 3309},
		{"mariadb", "/var/lib/opscairn-multidb-test/test-private.json", 3307},
	} {
		payload, err := os.ReadFile(target.file)
		if err != nil {
			t.Fatal("designated native query credential unavailable")
		}
		var secret struct{ Username, Password, Database string }
		err = json.Unmarshal(payload, &secret)
		clear(payload)
		if err != nil || secret.Username != "opscairn_test" || secret.Database != "opscairn_acceptance" {
			t.Fatal("native query test target mismatch")
		}
		id, err := f.databases.Save(ctx, f.admin, 0, dbworkspace.Input{
			Name: "native query " + target.engine, Engine: target.engine, Address: "127.0.0.1", Port: target.port,
			Database: secret.Database, Username: secret.Username, Password: &secret.Password, TLSMode: "require",
		})
		secret.Password = ""
		if err != nil {
			t.Fatal("native query resource setup failed")
		}
		if _, err := f.db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,false)", f.actor.ID, id); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, mode == operation.FullAccess); err != nil {
				t.Fatal(err)
			}
			outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: id, SQL: "SELECT COUNT(*) FROM transactional_test"}, nil)
			var result struct {
				Result   dbworkspace.Result `json:"result"`
				ReadOnly bool               `json:"read_only"`
				Isolated bool               `json:"isolated"`
			}
			if err != nil || outcome.Failed || json.Unmarshal(outcome.Data, &result) != nil || !result.ReadOnly || !result.Isolated || len(result.Result.Rows) != 1 {
				t.Fatal("native table query lost its independent read-only contract", target.engine, mode, err)
			}
			for _, statement := range []string{"SELECT * FROM write_view", "SELECT test_write()", "SELECT * FROM mysql.user"} {
				outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: id, SQL: statement}, nil)
				if err == nil && !outcome.Failed {
					t.Fatal("approval mode bypassed native query effects or secret boundary", target.engine, mode)
				}
			}
		}
		if _, err := f.db.Exec("DELETE FROM database_grants WHERE user_id=$1 AND connection_id=$2", f.actor.ID, id); err != nil {
			t.Fatal(err)
		}
		outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: id, SQL: "SELECT 1"}, nil)
		if err == nil && !outcome.Failed {
			t.Fatal("native query ignored resource revocation")
		}
		if err := f.databases.Archive(ctx, f.admin, id); err != nil {
			t.Fatal("native query resource cleanup failed")
		}
	}
	if f.reviewer.calls.Load() != 0 {
		t.Fatal("independent query was routed through approval review")
	}
}
