package dbworkspace

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"
)

// Only session-local temporary tables are created, including their comments.
func TestColumnCommentsPostgres(t *testing.T) {
	dsn := os.Getenv("OPSCAIRN_DATABASE_TEST_DSN")
	if dsn == "" {
		t.Skip("no database target configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open database failed")
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal("connect database failed")
	}
	defer conn.Close()
	_, err = conn.ExecContext(ctx, `CREATE TEMP TABLE comment_left (id integer);
        CREATE TEMP TABLE comment_right (id integer);
        COMMENT ON COLUMN comment_left.id IS '左侧编号';
        COMMENT ON COLUMN comment_right.id IS '右侧编号';
        INSERT INTO comment_left VALUES (1);
        INSERT INTO comment_right VALUES (2)`)
	if err != nil {
		t.Fatal("temporary fixture failed", err)
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	result, err := queryResult(ctx, conn, tx, `SELECT l.id AS renamed, r.id, l.id + r.id AS computed FROM comment_left l CROSS JOIN comment_right r`, &resultBudget{rows: MaxRows, bytes: MaxBytes})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || len(result.ColumnComments) != 3 || result.ColumnComments[0] != "左侧编号" || result.ColumnComments[1] != "右侧编号" || result.ColumnComments[2] != "" {
		t.Fatalf("source comments did not match aliases/join/expression: %#v", result.ColumnComments)
	}
	if target := jdbcInsertTarget("postgres", result.StatementSQL, result.nativeOrigins); target != nil {
		t.Fatal("join result exposed an INSERT target")
	}
	plain, err := queryResult(ctx, conn, tx, "SELECT id AS display_name FROM comment_left", &resultBudget{rows: MaxRows, bytes: MaxBytes})
	if err != nil {
		t.Fatal(err)
	}
	target := jdbcInsertTarget("postgres", plain.StatementSQL, plain.nativeOrigins)
	if target == nil || target.Table != "comment_left" || target.Columns[0].Name != "id" || target.Columns[0].Type != "int4" {
		t.Fatalf("native alias lost its typed source: %+v", target)
	}
	plain.InsertTarget = target
	if resultSummary(plain).InsertTarget != nil {
		t.Fatal("export target persisted in summary")
	}
	if len(resultSummary(result).ColumnComments) != 0 {
		t.Fatal("column comments persisted in summary")
	}
}
