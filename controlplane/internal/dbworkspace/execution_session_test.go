package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func executionTestDatabase(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_DATABASE_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("execution session integration requires temporary PostgreSQL")
		}
		t.Skip("requires isolated OPSCAIRN_DATABASE_TEST_DSN")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Host != "127.0.0.1" || (config.Database != "opscairn_workspace" && config.Database != "opscairn_exec_test") {
		t.Fatal("execution tests require a designated loopback temporary database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open temporary database")
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func executionScalar(t *testing.T, s *executionDatabaseSession, statement string) string {
	t.Helper()
	r, _, err := s.execute(context.Background(), statement)
	if err != nil || len(r.Rows) != 1 || len(r.Rows[0]) != 1 || r.Rows[0][0] == nil {
		t.Fatalf("scalar result err=%v", err)
	}
	return *r.Rows[0][0]
}

func TestExecutionDatabaseConnectionAndTransactions(t *testing.T) {
	db := executionTestDatabase(t)
	s, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	pid := executionScalar(t, s, "SELECT pg_backend_pid()")
	for _, statement := range []string{"CREATE TEMP TABLE execution_check (value integer)", "SET application_name='execution-session-fixture'"} {
		if _, _, err := s.execute(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, revision, err := s.execute(context.Background(), "INSERT INTO execution_check VALUES (1)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.end(context.Background(), revision-1, true); !errors.Is(err, ErrConflict) {
		t.Fatal("stale revision committed", err)
	}
	if executionScalar(t, s, "SELECT count(*) FROM execution_check") != "1" {
		t.Fatal("transaction did not retain its write")
	}
	state, err := s.end(context.Background(), s.revision, true)
	if err != nil || state != "committed" {
		t.Fatal(state, err)
	}
	if executionScalar(t, s, "SELECT value FROM execution_check") != "1" {
		t.Fatal("column-origin lookup did not use the pinned connection outside a transaction")
	}
	if executionScalar(t, s, "SELECT pg_backend_pid()") != pid || executionScalar(t, s, "SELECT current_setting('application_name')") != "execution-session-fixture" {
		t.Fatal("physical connection or session parameters replaced")
	}
	if _, err := s.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.execute(context.Background(), "INSERT INTO execution_check VALUES (2)"); err != nil {
		t.Fatal(err)
	}
	state, err = s.end(context.Background(), s.revision, false)
	if err != nil || state != "rolled_back" || executionScalar(t, s, "SELECT count(*) FROM execution_check") != "1" {
		t.Fatal("rollback failed", state, err)
	}
	if _, err := s.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.execute(context.Background(), "SELECT 1/0"); err == nil {
		t.Fatal("expected database error")
	}
	if _, err := s.end(context.Background(), s.revision, true); !errors.Is(err, ErrConflict) {
		t.Fatal("failed transaction committed")
	}
	if state, err := s.end(context.Background(), s.revision, false); err != nil || state != "rolled_back" {
		t.Fatal(state, err)
	}
}

func TestExecutionDatabaseDisconnectNeverReplacesConnection(t *testing.T) {
	db := executionTestDatabase(t)
	s, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	pid, err := strconv.Atoi(executionScalar(t, s, "SELECT pg_backend_pid()"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	var terminated bool
	if err := db.QueryRow("SELECT pg_terminate_backend($1)", pid).Scan(&terminated); err != nil || !terminated {
		t.Fatal("fixture could not terminate its own connection")
	}
	if _, _, err := s.execute(context.Background(), "SELECT 1"); err == nil {
		t.Fatal("dead connection reported success")
	}
	// PostgreSQL may first report FATAL as PgError; after that the session must
	// never acquire another pooled connection, including after rollback failure.
	if _, err := s.end(context.Background(), s.revision, false); err == nil {
		t.Fatal("disconnected rollback claimed confirmation")
	}
	_, _, err = s.execute(context.Background(), "SELECT pg_backend_pid()")
	if errors.Is(err, ErrBusy) {
		// Connection cleanup holds the operation lock. Confirm the final state.
		s.op.Lock()
		s.op.Unlock()
		_, _, err = s.execute(context.Background(), "SELECT pg_backend_pid()")
	}
	if !errors.Is(err, ErrConflict) {
		t.Fatal("lost connection was replaced", err)
	}
}

func TestExecutionDatabaseCancelInvalidatesSession(t *testing.T) {
	db := executionTestDatabase(t)
	s, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	if _, err := s.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := s.execute(ctx, "SELECT pg_sleep(20)"); err == nil {
		t.Fatal("cancel was ignored")
	}
	_, _, err = s.execute(context.Background(), "SELECT 1")
	if errors.Is(err, ErrBusy) {
		// Lifetime cancellation also schedules connection cleanup under op.
		// Wait for that cleanup rather than mistaking its lock for a revival.
		s.op.Lock()
		s.op.Unlock()
		_, _, err = s.execute(context.Background(), "SELECT 1")
	}
	if !errors.Is(err, ErrConflict) {
		t.Fatal("canceled session resurrected", err)
	}
}

func TestExecutionDatabaseReadWriteReadsRetainApprovalBoundary(t *testing.T) {
	db := executionTestDatabase(t)
	schema := "execution_effect_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	s, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	for _, statement := range []string{
		"CREATE TABLE " + schema + ".effects (value integer)",
		"CREATE FUNCTION " + schema + `.effect() RETURNS integer LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO ` + schema + `.effects VALUES (1);
    RETURN 1;
END $$`,
		"CREATE VIEW " + schema + ".effect_view AS SELECT " + schema + ".effect() AS value",
	} {
		if _, _, err := s.execute(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	query := "SELECT * FROM " + schema + ".effect_view"
	if risk, _ := ClassifyExecutionSQLInTransaction(query, false); risk != "read" {
		t.Fatal("automatic read classification changed", risk)
	}
	_, _, err = s.execute(context.Background(), query)
	var diagnostic *pgconn.PgError
	if !errors.As(err, &diagnostic) || diagnostic.Code != "25006" {
		t.Fatal("automatic READ ONLY did not block the view's hidden INSERT", err)
	}
	if _, err := s.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if risk, code := ClassifyExecutionSQLInTransaction(query, s.tx != nil); risk != "unknown" || code != "sql_transaction_read_unprotected" {
		t.Fatal("READ WRITE view execution did not require a policy decision", risk, code)
	}
	// A caller may proceed only after the Operation approval gate. The database
	// primitive keeps the original transaction semantics for an approved call.
	if _, _, err := s.execute(context.Background(), query); err != nil {
		t.Fatal(err)
	}
	count := "SELECT count(*) FROM " + schema + ".effects"
	if executionScalar(t, s, count) != "1" {
		t.Fatal("approved call did not execute in the original transaction")
	}
	if state, err := s.end(context.Background(), s.revision, false); err != nil || state != "rolled_back" {
		t.Fatal(state, err)
	}
	if executionScalar(t, s, count) != "0" {
		t.Fatal("transaction was replaced or its rollback semantics changed")
	}
}

func TestExecutionDatabaseUnresolvedPredicatesRetainApprovalBoundary(t *testing.T) {
	db := executionTestDatabase(t)
	s, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	for _, statement := range []string{
		"CREATE TEMP TABLE execution_predicate_check (id integer NOT NULL, flag boolean NOT NULL, value integer)",
		"INSERT INTO execution_predicate_check VALUES (1, true, 0), (2, false, 0)",
	} {
		if _, _, err := s.execute(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, predicate := range []string{
		"true IS TRUE",
		"COALESCE(NULL, true)",
		"EXISTS (SELECT 1)",
		"1+1=2",
		"id=id",
		"id>=0 OR id<0",
		"id<>1 OR id=1",
		"flag IN (true, false)",
		"NOT (id<>id)",
		"'true'::boolean",
	} {
		t.Run(predicate, func(t *testing.T) {
			statement := "UPDATE execution_predicate_check SET value=value+1 WHERE " + predicate
			risk, code := ClassifyExecutionSQL(statement)
			if risk != "unknown" && risk != "dangerous" {
				t.Errorf("whole-table predicate became an ordinary write: risk=%s code=%s", risk, code)
			}
			if _, err := s.begin(context.Background()); err != nil {
				t.Fatal(err)
			}
			// Execute only in this isolated, rolled-back database transaction to
			// verify the predicate's actual row coverage, not an AI approval.
			result, _, err := s.execute(context.Background(), statement)
			if err != nil || result.Affected != 2 {
				t.Fatalf("predicate did not affect both fixture rows: affected=%d err=%v", result.Affected, err)
			}
			if state, err := s.end(context.Background(), s.revision, false); err != nil || state != "rolled_back" {
				t.Fatal(state, err)
			}
		})
	}
	if executionScalar(t, s, "SELECT sum(value) FROM execution_predicate_check") != "0" {
		t.Fatal("predicate checks left a committed change")
	}
}
