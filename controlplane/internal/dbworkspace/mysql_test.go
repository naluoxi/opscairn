package dbworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMySQLSyntaxAdmission(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		read bool
	}{
		{"SELECT 1, NULL, '中文;字符串'", true},
		{"WITH c AS (SELECT 1 AS n) SELECT n FROM c", true},
		{"SELECT COUNT(*) FROM items", true},
		{"SELECT * FROM items FOR UPDATE", false},
		{"SELECT * FROM items INTO OUTFILE '/tmp/out'", false},
		{"SELECT @n := 3", false},
		{"SELECT GET_LOCK('name', 1)", false},
		{"SELECT custom_effect()", false},
		{"SELECT (SELECT custom_effect())", false},
		{"SELECT * FROM items WHERE EXISTS (SELECT GET_LOCK('n',1))", false},
		{"UPDATE items SET value=2", false},
		{"EXPLAIN SELECT * FROM items", true},
		{"EXPLAIN ANALYZE SELECT * FROM items", false},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			parts, err := mysqlStatements(tc.sql)
			if err != nil || len(parts) != 1 {
				t.Fatalf("parse failed: %v", err)
			}
			if mysqlReadOnly(parts[0], false) != tc.read {
				t.Fatalf("read-only classification, want %v", tc.read)
			}
			if parts[0].OriginalText() != tc.sql {
				t.Fatal("parser changed original statement")
			}
		})
	}
	for _, sql := range []string{"SELECT 1 /*! UNION SELECT custom_effect() */", "/*M! SELECT 1 */", "SELECT 'unterminated"} {
		if _, err := mysqlStatements(sql); err == nil {
			t.Fatal("unsupported syntax admitted")
		}
	}
	plan, err := mysqlPlan("SELECT '中文;'; /* retained */ SELECT 2; START TRANSACTION; SELECT 3")
	if err != nil || len(plan.Steps) != 4 || plan.Steps[2].Kind != "begin" {
		t.Fatalf("invalid plan: %+v %v", plan, err)
	}
	for _, tc := range []struct {
		sql, kind string
	}{
		{"/* 中文 */ BEGIN", "begin"},
		{"START TRANSACTION WITH CONSISTENT SNAPSHOT", "begin"},
		{"COMMIT", "commit"},
		{"COMMIT AND NO CHAIN", "commit"},
		{"ROLLBACK", "rollback"},
		{"COMMIT AND CHAIN", "unsupported"},
		{"ROLLBACK RELEASE", "unsupported"},
		{"ROLLBACK TO SAVEPOINT prior", "unsupported"},
		{"START TRANSACTION READ ONLY", "unsupported"},
		{"SET autocommit=1", "unsupported"},
	} {
		plan, err := mysqlPlan(tc.sql)
		if err != nil || !plan.HasControls || len(plan.Steps) != 1 || plan.Steps[0].Kind != tc.kind || strings.TrimSpace(plan.Steps[0].SQL) != tc.sql {
			t.Fatalf("native control plan lost original syntax or options: %s %+v %v", tc.sql, plan, err)
		}
	}
	for _, sql := range []string{
		"PREPARE s FROM 'SET autocommit=0'", "EXECUTE s", "DEALLOCATE PREPARE s",
		"SET ROLE ALL", "SET NAMES utf8mb4", "CALL change_session()",
	} {
		parts, err := mysqlStatements(sql)
		if err != nil || len(parts) != 1 || !mysqlControl(parts[0]) {
			t.Fatalf("session control not blocked: %s", sql)
		}
	}
}

func TestMySQLQueryAdmission(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb"} {
		if code := QuerySQLAdmissionForEngine(engine, "SELECT 1 AS `value`"); code != "" {
			t.Fatal("native identifier syntax rejected", code)
		}
		for _, sql := range []string{"UPDATE t SET v=1", "SELECT 1; SELECT 2", "SELECT custom_effect()", "SELECT * FROM t FOR UPDATE", "SHOW CREATE USER root", "EXECUTE s"} {
			if QuerySQLAdmissionForEngine(engine, sql) == "" {
				t.Fatal("query admitted unsupported effects", sql)
			}
		}
		if QuerySQLAdmissionForEngine(engine, "SELECT * FROM mysql.user") != "sql_resource_scope_unavailable" {
			t.Fatal("server catalog admitted")
		}
		for _, sql := range []string{"SELECT * FROM app.definer_view", "SELECT * FROM app.locking_view", "SELECT * FROM transactional_test"} {
			if QuerySQLAdmissionForEngine(engine, sql) != "" {
				t.Fatal("catalog-check candidate rejected before actual object inspection", sql)
			}
		}
		for _, stmt := range []string{"SELECT IS_FREE_LOCK('sample')", "SELECT IS_USED_LOCK('sample')"} {
			if QuerySQLAdmissionForEngine(engine, stmt) != "" || mysqlAIAdmission(stmt, false) != "sql_query_capability_unavailable" {
				t.Fatal("lock inspection changed the read/write execution policy", stmt)
			}
		}
		const metadata = "SELECT table_name FROM information_schema.tables"
		if QuerySQLAdmissionForEngine(engine, metadata) != "" || validateIndependentMySQLQuery("app", metadata) != nil {
			t.Fatal("independent metadata query rejected")
		}
		for _, statement := range []string{metadata + " JOIN items", metadata + " JOIN other.items",
			metadata + " UNION SELECT name FROM mysql.user",
			metadata + " WHERE EXISTS (SELECT 1 FROM items)",
		} {
			if QuerySQLAdmissionForEngine(engine, statement) != "sql_resource_scope_unavailable" {
				t.Fatal("mixed metadata read bypassed table guards", statement)
			}
		}
	}
	if QuerySQLAdmissionForEngine("unsupported", "SELECT 1 FROM dual") == "" {
		t.Fatal("unimplemented engine used PostgreSQL admission")
	}
}

func TestMySQLClientSequenceUsesAST(t *testing.T) {
	for _, tc := range []struct {
		statement string
		failed    bool
		want      string
	}{
		{"SELECT 'CREATE TABLE x; -- ddl'", false, "4"},
		{"/* CREATE TABLE ignored */ select 1", false, "4"},
		{"select missing_column", true, "3"},
		{"/* 中文 */ cReAtE TABLE x(id INT)", false, "0"},
		{"CREATE TABLE x(id INT)", true, "0"},
		{"CREATE TEMPORARY TABLE x(id INT)", false, "0"},
		{"ALTER TABLE x ADD COLUMN value INT", false, "0"},
		{"DROP TABLE x", false, "0"},
		{"TRUNCATE TABLE x", false, "0"},
		{"LOCK TABLES x READ", false, "0"},
		{"UNLOCK TABLES", false, "0"},
		{"ANALYZE TABLE x", false, "0"},
		{"FLUSH TABLES", false, "0"},
		{"BEGIN", false, "0"},
	} {
		parts, err := mysqlStatements(tc.statement)
		if err != nil || len(parts) != 1 {
			t.Fatal("counter test syntax unavailable", tc.statement)
		}
		var runErr error
		if tc.failed {
			runErr = errors.New("confirmed native statement error")
		}
		if got := mysqlNextSequence("3", parts[0], runErr); got != tc.want {
			t.Fatalf("AST counter %q got %s want %s", tc.statement, got, tc.want)
		}
	}
}

// Explicitly opt into the dedicated CT161 instance through a protected local
// SSH forward. Never accept an arbitrary business DSN or print credentials.
func TestMariaDBRealAutomatic(t *testing.T) {
	testMySQLRealAutomatic(t, "OPSCAIRN_MARIADB_TEST_PRIVATE", "mariadb", 13307)
}

func TestMySQLRealAutomatic(t *testing.T) {
	testMySQLRealAutomatic(t, "OPSCAIRN_MYSQL_TEST_PRIVATE", "mysql", 13308)
}

func TestMySQL57RealAutomatic(t *testing.T) {
	testMySQLRealAutomatic(t, "OPSCAIRN_MYSQL57_TEST_PRIVATE", "mysql", 13309)
}

func testMySQLRealAutomatic(t *testing.T, variable, engine string, port int) {
	t.Helper()
	file := os.Getenv(variable)
	if file == "" {
		t.Skip("dedicated CT161 database not selected")
	}
	encoded, err := os.ReadFile(file)
	if err != nil {
		t.Fatal("private test configuration unavailable")
	}
	defer clear(encoded)
	var secret struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Database string `json:"database"`
	}
	if json.Unmarshal(encoded, &secret) != nil || secret.Database != "opscairn_acceptance" || secret.Username != "opscairn_test" {
		t.Fatal("not the dedicated test account")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := Connection{Engine: engine, Address: "127.0.0.1", Port: port, Database: secret.Database, Username: secret.Username, TLSMode: "require"}
	db, err := (&Service{}).openMySQL(ctx, c, secret.Password)
	if err != nil {
		t.Fatal("connector failed")
	}
	defer db.Close()
	var result Result
	if _, err := executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "SELECT @@session.autocommit", ReadOnly: true}, &result); err != nil || len(result.Rows) != 1 || *result.Rows[0][0] != "1" {
		t.Fatal("automatic connection inherited disabled autocommit")
	}
	count, err := executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "SELECT NULL AS n, '' AS e, '中文;保留' AS text, CAST(9223372036854775807 AS SIGNED) AS big", ReadOnly: true}, &result)
	if err != nil || count != 1 || len(result.Rows) != 1 || result.Rows[0][0] != nil || *result.Rows[0][1] != "" || *result.Rows[0][2] != "中文;保留" || *result.Rows[0][3] != "9223372036854775807" {
		t.Fatalf("native read failed, code=%s", result.ErrorCode)
	}
	query, args := mysqlMetadata("columns", "opscairn_acceptance", "transactional_test")
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal("connection unavailable")
	}
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		t.Fatal("metadata failed")
	}
	metadata, err := collect(rows)
	conn.Close()
	if err != nil || len(metadata.Rows) != 2 {
		t.Fatal("wrong metadata")
	}
	count, err = executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "UPDATE transactional_test SET value=CONCAT('verified-',CONNECTION_ID()) WHERE id=1; SELECT value FROM transactional_test WHERE id=1"}, &result)
	if err != nil || count != 2 || len(result.ResultSets) != 2 || result.ResultSets[0].Affected != 1 || !strings.HasPrefix(*result.Rows[0][0], "verified-") {
		t.Fatalf("native write/read failed, code=%s", result.ErrorCode)
	}
	count, err = executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "SELECT missing_column FROM transactional_test; UPDATE transactional_test SET value='must_not_run' WHERE id=1"}, &result)
	if err == nil || count != 1 || result.ErrorCode != "MYSQL-1054" || len(result.ResultSets) != 1 {
		t.Fatal("native failure did not stop batch")
	}
	count, err = executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "START TRANSACTION; UPDATE transactional_test SET value='must_not_run' WHERE id=1"}, &result)
	if err == nil || count != 0 {
		t.Fatal("unmanaged transaction dispatched")
	}
	count, err = executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "SELECT value FROM transactional_test WHERE id=1", ReadOnly: true}, &result)
	if err != nil || count != 1 || !strings.HasPrefix(*result.Rows[0][0], "verified-") {
		t.Fatal("statement following failure was executed")
	}
	count, err = executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "EXPLAIN SELECT * FROM transactional_test", ReadOnly: true}, &result)
	if err != nil || count != 1 || len(result.Columns) == 0 || len(result.Rows) == 0 {
		t.Fatal("EXPLAIN results were discarded")
	}
	count, err = executeMySQLAutomatic(ctx, db, c.Engine, preparedSQL{SQL: "SELECT * FROM write_view", ReadOnly: true}, &result)
	if err == nil || count != 1 || result.ErrorCode != "MYSQL-1792" {
		t.Fatalf("native READ ONLY failed to reject hidden write: %s", result.ErrorCode)
	}
	c.TLSMode = "verify-full"
	strict, err := (&Service{}).openMySQL(ctx, c, secret.Password)
	if err != nil {
		t.Fatal("strict connector failed")
	}
	defer strict.Close()
	if strict.PingContext(ctx) == nil {
		t.Fatal("self-signed server unexpectedly trusted")
	}
	if strings.Contains(result.ErrorMessage, secret.Password) {
		t.Fatal("credential leaked")
	}
}
