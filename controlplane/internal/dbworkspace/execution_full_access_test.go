package dbworkspace

import (
	"context"
	"errors"
	"testing"
)

func TestFullAccessSQLAdmissionOnlyChecksToolShape(t *testing.T) {
	for _, statement := range []string{
		"SELECT custom_effect()", "SELECT pg_read_file('/example')", "DROP TABLE example CASCADE",
		"CREATE ROLE example PASSWORD 'synthetic-value'", "CREATE DATABASE example", "SET ROLE example",
		"COPY example TO '/example'", "SELECT 1; SELECT 2", "SET TRANSACTION READ ONLY",
		"DO $$ BEGIN PERFORM 1; END $$",
	} {
		if code := FullAccessSQLAdmission(statement); code != "" {
			t.Errorf("Full content was subject to a semantic gate: %q %s", statement, code)
		}
	}
	for _, statement := range []string{"BEGIN", "COMMIT", "ROLLBACK", "SAVEPOINT example", "SELECT 1; COMMIT"} {
		if code := FullAccessSQLAdmission(statement); code != "sql_transaction_tool_required" {
			t.Errorf("managed transaction control escaped its tool contract: %q %s", statement, code)
		}
	}
	for _, statement := range []string{"", " ", "SELECT FROM", "SELECT\x00 1"} {
		if code := FullAccessSQLAdmission(statement); code != "invalid_sql" {
			t.Errorf("invalid SQL tool arguments were accepted: %q %s", statement, code)
		}
	}
}

func TestExecutionDatabaseFullAccessKeepsConnectionAndTransactions(t *testing.T) {
	db := executionTestDatabase(t)
	s, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	ctx := context.Background()
	run := func(statement string) Result {
		t.Helper()
		result, _, err := s.executeWithDatabaseRole(ctx, statement, s.revision)
		if err != nil {
			t.Fatalf("Full execution failed: %v", err)
		}
		return result
	}
	pid := executionScalar(t, s, "SELECT pg_backend_pid()")
	run("CREATE TEMP TABLE full_access_effects(value integer)")
	run(`CREATE FUNCTION pg_temp.full_access_effect() RETURNS integer LANGUAGE plpgsql AS $$
BEGIN INSERT INTO full_access_effects VALUES(7); RETURN 7; END $$`)
	// This SELECT writes through a function. execute_sql Full must not silently
	// wrap it in the independent query tool's READ ONLY contract.
	run("SELECT pg_temp.full_access_effect()")
	if count := executionScalar(t, s, "SELECT count(*) FROM full_access_effects"); count != "1" {
		t.Fatal("Full did not execute the original function exactly once", count)
	}
	if _, _, err := s.executeWithDatabaseRole(ctx, "INSERT INTO full_access_effects VALUES(99)", s.revision-1); !errors.Is(err, ErrConflict) {
		t.Fatal("stale revision changed the original connection", err)
	}
	if _, err := s.begin(ctx); err != nil {
		t.Fatal(err)
	}
	run("SELECT pg_temp.full_access_effect()")
	if count := executionScalar(t, s, "SELECT count(*) FROM full_access_effects"); count != "2" {
		t.Fatal("Full lost its original transaction", count)
	}
	if state, err := s.end(ctx, s.revision, false); err != nil || state != "rolled_back" {
		t.Fatal("rollback", state, err)
	}
	if count := executionScalar(t, s, "SELECT count(*) FROM full_access_effects"); count != "1" {
		t.Fatal("rollback did not undo the pending Full write", count)
	}
	if _, err := s.begin(ctx); err != nil {
		t.Fatal(err)
	}
	run("SELECT pg_temp.full_access_effect()")
	if state, err := s.end(ctx, s.revision, true); err != nil || state != "committed" {
		t.Fatal("commit", state, err)
	}
	if count := executionScalar(t, s, "SELECT count(*) FROM full_access_effects"); count != "2" {
		t.Fatal("commit did not retain the Full write", count)
	}
	if _, _, err := s.executeWithDatabaseRole(ctx, "BEGIN", s.revision); !errors.Is(err, ErrInvalid) || s.tx != nil {
		t.Fatal("Full bypassed the managed transaction tools", err)
	}
	if _, err := s.begin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.executeWithDatabaseRole(ctx, "SELECT 1/0", s.revision); err == nil || !s.failed {
		t.Fatal("native SQL failure did not preserve failed transaction state", err)
	}
	if _, err := s.end(ctx, s.revision, true); !errors.Is(err, ErrConflict) {
		t.Fatal("failed transaction was committed", err)
	}
	if _, err := s.end(ctx, s.revision, false); err != nil {
		t.Fatal(err)
	}
	if current := executionScalar(t, s, "SELECT pg_backend_pid()"); current != pid {
		t.Fatal("Full silently replaced the physical database connection", current, pid)
	}
}
