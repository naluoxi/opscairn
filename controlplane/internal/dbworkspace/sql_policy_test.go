package dbworkspace

import "testing"

func TestSQLConfirmationPolicy(t *testing.T) {
	for _, query := range []string{
		"SELECT * FROM agents", "-- comment\n SELECT 'DELETE; UPDATE' AS value;",
		`SELECT "update" FROM "select"`, "SELECT count(*), max(id) FROM agents",
		"WITH sample AS (SELECT 1 AS id) SELECT * FROM sample", "SELECT 1 UNION SELECT 2",
		"SELECT pg_catalog.count(*) FROM agents", "SHOW search_path", "VALUES (1),(2)",
		"SELECT 1; SELECT 2;", "SELECT ';'; SHOW search_path; VALUES (3)",
	} {
		if !readOnlySQL(query) {
			t.Errorf("ordinary read asked for confirmation: %s", query)
		}
	}
	for _, query := range []string{
		"INSERT INTO agents VALUES(1)", "UPDATE agents SET id=1", "DROP TABLE agents",
		"WITH changed AS (DELETE FROM agents RETURNING *) SELECT * FROM changed",
		"SELECT * INTO copied_agents FROM agents", "SELECT * FROM agents FOR UPDATE",
		"SELECT nextval('seq')", "SELECT setval('seq',42)", "SELECT set_config('transaction_read_only','off',true)",
		"SELECT my_schema.count(*) FROM agents", "SELECT custom_function()", "SELECT pg_sleep(1)",
		"SELECT 1; DELETE FROM agents", "SELECT 1; SELECT nextval('seq')",
		"SELECT 1; SELECT * FROM agents FOR UPDATE", "SELECT 1; BEGIN; SELECT 2", "EXPLAIN ANALYZE DELETE FROM agents", "CALL proc()", "invalid sql",
	} {
		if readOnlySQL(query) {
			t.Errorf("uncertain or mutating SQL skipped confirmation: %s", query)
		}
	}
}

func TestReadOnlyStatementBoundaries(t *testing.T) {
	query := "-- 中文; comment\nSELECT '中文;值' AS value; /* ; */ SELECT $$a;b$$; SELECT 3;"
	statements := readOnlyStatements(query)
	if len(statements) != 3 {
		t.Fatalf("got %d statements", len(statements))
	}
	for _, statement := range statements {
		if !readOnlySQL(statement) || len(readOnlyStatements(statement)) != 1 {
			t.Fatalf("invalid parser boundary: %q", statement)
		}
	}
	for _, query := range []string{"", ";;", "-- comment only", "SELECT 1; invalid"} {
		if readOnlySQL(query) {
			t.Fatalf("empty or invalid batch allowed: %q", query)
		}
	}
}
