package dbworkspace

import (
	"context"
	"testing"
)

func TestSQLControlPlan(t *testing.T) {
	for sql, kind := range map[string]string{
		"BEGIN": "begin", "START TRANSACTION": "begin", "BEGIN WORK": "begin",
		"COMMIT": "commit", "END WORK": "commit", "ROLLBACK": "rollback", "ABORT": "rollback",
		"SAVEPOINT a": "unsupported", "ROLLBACK TO a": "unsupported",
		"COMMIT AND CHAIN": "unsupported", "BEGIN READ ONLY": "unsupported",
	} {
		plan := planSQL(sql)
		if !plan.HasControls || len(plan.Steps) != 1 || plan.Steps[0].Kind != kind {
			t.Errorf("%s: %#v", sql, plan)
		}
	}
	plan := planSQL("-- 开始\nBEGIN; SELECT ';'; UPDATE x SET y=$$a;b$$; COMMIT; SELECT 2")
	if !plan.HasControls || len(plan.Steps) != 5 || plan.Steps[1].SQL != " SELECT ';'" || plan.Steps[3].Kind != "commit" {
		t.Fatalf("script boundaries: %#v", plan)
	}
	if planSQL("SELECT 'BEGIN; COMMIT'").HasControls || plainControl("BEGIN; COMMIT", "begin") {
		t.Fatal("literal or mixed script treated as one control")
	}
}

func TestSQLControlPlanCommentDelimiter(t *testing.T) {
	plan := planSQL("BEGIN;\nSELECT 1 -- comment;\n;\nSELECT 2;\nCOMMIT;")
	if len(plan.Steps) != 4 || plan.Steps[1].JoinWithNext != "" || plan.Steps[1].SQL != "\nSELECT 1 -- comment;\n" {
		t.Fatalf("PostgreSQL parser delimiter metadata changed: %+v", plan)
	}
	joined := plan.Steps[1].SQL + ";\n" + plan.Steps[2].SQL
	if len(planSQL(joined).Steps) != 2 {
		t.Fatal("a semicolon in a line comment swallowed the real separator")
	}
	native, err := mysqlPlan("BEGIN; SELECT 1 -- comment;\n; SELECT 2; COMMIT;")
	if err != nil || len(native.Steps) != 4 || native.Steps[1].JoinWithNext != "\n" {
		t.Fatalf("MySQL parser separator was not preserved: %+v %v", native, err)
	}
	joined = native.Steps[1].SQL + native.Steps[1].JoinWithNext + native.Steps[2].SQL
	parts, err := mysqlStatements(joined)
	if err != nil || len(parts) != 2 || parts[1].OriginalText()[0] == ';' {
		t.Fatal("MySQL plan introduced an empty statement into a driver fragment")
	}
}

func TestSQLControlPlanCommentDelimiterRealPostgres(t *testing.T) {
	db := executionTestDatabase(t)
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	plan := planSQL("BEGIN;\nSELECT 1 -- comment;\n;\nSELECT 2;\nCOMMIT;")
	joined := plan.Steps[1].SQL + ";\n" + plan.Steps[2].SQL
	var result Result
	count := 0
	if err := executeStatements(ctx, conn, tx, batchStatements(joined), &result, &count); err != nil || count != 2 || len(result.ResultSets) != 2 {
		t.Fatalf("PG comment delimiter regression: count=%d err=%v", count, err)
	}
	for index, value := range []string{"1", "2"} {
		rows := result.ResultSets[index].Rows
		if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0] == nil || *rows[0][0] != value {
			t.Fatal("PG script lost a query result")
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal("PG script left its transaction aborted", err)
	}
}
