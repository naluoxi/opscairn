package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func independentReadOnlyQuery(ctx context.Context, db *sql.DB, statement string, check func(context.Context) error) (Result, error) {
	return readOnlyQueryWithBudget(ctx, db, statement, check, &resultBudget{rows: MaxRows, bytes: MaxBytes})
}

func TestIndependentQueryAcceptsShapeWithoutClaimingFunctionSafety(t *testing.T) {
	for _, statement := range []string{
		"SELECT 1", "SELECT side_effect()", "SELECT * FROM effect_view",
		"SHOW transaction_read_only", "WITH values AS (SELECT 1) SELECT * FROM values",
		"SELECT ';COMMIT;SET TRANSACTION READ WRITE'",
	} {
		if postgresQueryAdmission(statement) != "" {
			t.Errorf("query shape rejected: %q", statement)
		}
	}
	for _, statement := range []string{
		"", " ", "SELECT FROM", "SELECT 1\x00", "BEGIN", "COMMIT", "ROLLBACK",
		"SET TRANSACTION READ WRITE", "SET default_transaction_read_only=off",
		"SELECT 1; SELECT 2", "SELECT 1; COMMIT; UPDATE items SET value=0",
		"UPDATE items SET value=0", "CREATE TEMP TABLE items(id integer)",
		strings.Repeat(" ", 64*1024) + "SELECT 1",
	} {
		if postgresQueryAdmission(statement) == "" {
			t.Errorf("non-query or multi-statement input accepted: %q", statement[:min(len(statement), 100)])
		}
	}
}

func TestIndependentReadOnlyQueryRejectsPersistentWrites(t *testing.T) {
	db := executionTestDatabase(t)
	db.SetMaxIdleConns(0)
	schema := "query_effect_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	for _, statement := range []string{
		"CREATE TABLE " + schema + ".effects(value integer)",
		"CREATE FUNCTION " + schema + `.effect() RETURNS integer LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO ` + schema + `.effects VALUES(1);
    RETURN 1;
END $$`,
		"CREATE VIEW " + schema + ".effect_view AS SELECT " + schema + ".effect() AS value",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		"SELECT " + schema + ".effect()", "SELECT * FROM " + schema + ".effect_view",
		"WITH changed AS (INSERT INTO " + schema + ".effects VALUES(1)) SELECT 1",
		"WITH changed AS (INSERT INTO " + schema + ".effects VALUES(1) RETURNING value) SELECT * FROM changed",
	} {
		result, err := independentReadOnlyQuery(context.Background(), db, statement, nil)
		var diagnostic *pgconn.PgError
		if !errors.As(err, &diagnostic) || diagnostic.Code != "25006" || result.ErrorCode != "25006" || result.ErrorMessage != diagnostic.Message {
			t.Errorf("persistent write did not retain native read-only diagnostic: sql=%q result=%+v err=%v", statement, result, err)
		}
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM " + schema + ".effects").Scan(&count); err != nil || count != 0 {
		t.Fatal("read-only query committed a hidden write", count, err)
	}
	result, err := independentReadOnlyQuery(context.Background(), db, "SHOW transaction_read_only", nil)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] == nil || *result.Rows[0][0] != "on" || result.TransactionState != "rolled_back" {
		t.Fatalf("native read-only transaction was not active/ended: result=%+v err=%v", result, err)
	}
	result, err = independentReadOnlyQuery(context.Background(), db, "SELECT 1/0", nil)
	if !errors.As(err, new(*pgconn.PgError)) || result.ErrorCode != "22012" || result.ErrorMessage == "" {
		t.Fatalf("ordinary PG diagnostic was lost: result=%+v err=%v", result, err)
	}
	result, err = independentReadOnlyQuery(context.Background(), db, "SELECT set_config('transaction_read_only','off',true)", nil)
	if err == nil || result.ErrorCode != "25001" {
		t.Fatalf("query could switch its transaction to READ WRITE: result=%+v err=%v", result, err)
	}
	if db.Stats().InUse != 0 {
		t.Fatal("query retained its dedicated connection")
	}
}

func TestIndependentReadOnlyQueryCannotObserveExecutionState(t *testing.T) {
	db := executionTestDatabase(t)
	queryDB := executionTestDatabase(t)
	queryDB.SetMaxIdleConns(0)
	schema := "query_isolation_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := db.Exec("CREATE SCHEMA " + schema + "; CREATE TABLE " + schema + ".items(id integer)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	execute, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(execute.close)
	for _, statement := range []string{
		"CREATE TEMP TABLE execution_private(value integer)",
		"INSERT INTO execution_private VALUES(7)",
		"SET application_name='execute-private'",
	} {
		if _, _, err := execute.execute(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	pid := executionScalar(t, execute, "SELECT pg_backend_pid()")
	if _, err := execute.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execute.execute(context.Background(), "INSERT INTO "+schema+".items VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	revision := execute.revision
	query := func(statement string) Result {
		t.Helper()
		result, err := independentReadOnlyQuery(context.Background(), queryDB, statement, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := query("SELECT pg_backend_pid()::text, count(*)::text FROM " + schema + ".items")
	if len(result.Rows) != 1 || *result.Rows[0][0] == pid || *result.Rows[0][1] != "0" {
		t.Fatalf("query borrowed execute's connection or uncommitted rows: %+v", result)
	}
	if result, err := independentReadOnlyQuery(context.Background(), queryDB, "SELECT * FROM execution_private", nil); err == nil || result.ErrorCode != "42P01" {
		t.Fatalf("query observed execute's temporary table: result=%+v err=%v", result, err)
	}
	result = query("SELECT current_setting('application_name')")
	if *result.Rows[0][0] == "execute-private" {
		t.Fatal("query inherited execute's session parameter")
	}
	query("SELECT set_config('application_name','query-only',false)")
	result = query("SELECT current_setting('application_name')")
	if *result.Rows[0][0] == "query-only" {
		t.Fatal("query state leaked to a later connection")
	}
	if execute.revision != revision || execute.tx == nil || execute.failed {
		t.Fatal("query changed the original execution transaction")
	}
	if executionScalar(t, execute, "SELECT count(*) FROM "+schema+".items") != "1" {
		t.Fatal("original execution did not retain its uncommitted row")
	}
	if _, err := execute.end(context.Background(), execute.revision, true); err != nil {
		t.Fatal(err)
	}
	if result = query("SELECT count(*) FROM " + schema + ".items"); *result.Rows[0][0] != "1" {
		t.Fatal("query did not observe committed data")
	}
}

func TestIndependentReadOnlyQueryLimitsAndCancellation(t *testing.T) {
	db := executionTestDatabase(t)
	db.SetMaxIdleConns(0)
	result, err := independentReadOnlyQuery(context.Background(), db, "SELECT generate_series(1,501)", nil)
	if err != nil || len(result.Rows) != MaxRows || !result.Truncated || result.Affected != 501 {
		t.Fatalf("query result limit changed: rows=%d truncated=%t affected=%d err=%v", len(result.Rows), result.Truncated, result.Affected, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := independentReadOnlyQuery(ctx, db, "SELECT pg_sleep(10)", nil); err == nil {
		t.Fatal("query ignored its cancelled deadline")
	}
	if db.Stats().InUse != 0 {
		t.Fatal("cancelled query retained its dedicated connection")
	}
}

func TestPlanReadOnlyBatchAcceptsOnlySupportedQueries(t *testing.T) {
	for _, engine := range []string{"postgres", "mysql", "mariadb"} {
		t.Run(engine, func(t *testing.T) {
			connection := Connection{Engine: engine, Database: "test"}
			plan, err := planReadOnlyBatch(connection, "SELECT ';' AS value; SELECT 2")
			if err != nil || len(plan.Steps) != 2 {
				t.Fatalf("quoted delimiter split a single query: %+v, %v", plan, err)
			}
			for _, statement := range []string{
				"SELECT 1; UPDATE widgets SET qty=4 WHERE id=1",
				"SELECT 1; BEGIN",
				"SELECT 1; COMMIT",
				"SELECT 1; SET autocommit=0",
				"SELECT 1; SELECT FROM",
			} {
				if plan, err := planReadOnlyBatch(connection, statement); !errors.Is(err, ErrReadOnlySQL) || len(plan.Steps) != 0 {
					t.Errorf("statement produced a dispatchable plan: %q, %+v, %v", statement, plan, err)
				}
			}
		})
	}
}

func TestReadOnlySideEffectsRejectedBeforeDispatch(t *testing.T) {
	pg := []string{"pg_cancel_backend", "pg_terminate_backend", "pg_advisory_lock", "pg_advisory_lock_shared", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared", "pg_try_advisory_lock", "pg_try_advisory_lock_shared", "pg_try_advisory_xact_lock", "pg_try_advisory_xact_lock_shared", "pg_advisory_unlock", "pg_advisory_unlock_shared", "pg_advisory_unlock_all"}
	locks := []string{"get_lock", "release_lock", "release_all_locks", "service_get_read_locks", "service_get_write_locks", "service_release_locks"}
	for engine, names := range map[string][]string{"postgres": pg, "mysql": locks, "mariadb": locks} {
		for _, name := range names {
			query := "SELECT (SELECT " + name + "())"
			if engine == "postgres" {
				query = "WITH probe AS (SELECT pg_catalog." + name + "()) SELECT * FROM probe"
			}
			if code := QuerySQLAdmissionForEngine(engine, query); code != "sql_read_only_side_effect" {
				t.Fatalf("%s: independent admission for %s = %q", engine, name, code)
			}
			for _, driver := range []string{"", "jdbc"} {
				c := Connection{Engine: engine, JDBCDriverID: driver}
				if _, err := planReadOnlyBatch(c, "SELECT 1; "+query); !errors.Is(err, ErrReadOnlySQL) {
					t.Fatalf("%s: read-only batch accepted %s: %v", engine, name, err)
				}
				if err := validateIndependentQuery(c, query); !errors.Is(err, ErrReadOnlySQL) {
					t.Fatalf("%s: independent dispatch accepted %s: %v", engine, name, err)
				}
			}
			// A nil connection proves an admitted call cannot reach a driver here.
			var err error
			if engine == "postgres" {
				_, err = independentReadOnlyQuery(context.Background(), nil, query, nil)
			} else {
				_, err = guardedMySQLQuery(context.Background(), nil, "demo", query, nil)
			}
			if !errors.Is(err, ErrReadOnlySQL) {
				t.Fatalf("%s: dispatch boundary for %s: %v", engine, name, err)
			}
		}
		for _, q := range []string{"SELECT token, password, api_key FROM demo", "SELECT 1 AS pg_cancel_backend", "SELECT 'get_lock()'"} {
			if code := QuerySQLAdmissionForEngine(engine, q); code != "" {
				t.Fatal(engine, q, code)
			}
		}
	}
}

func TestPostgresReadOnlyOrdinaryExpressions(t *testing.T) {
	for _, q := range []string{
		"WITH n AS (SELECT sqrt(81) AS x) SELECT x BETWEEN 7 AND 10 FROM n",
		"SELECT * FROM ordinary_view", "SELECT r FROM records r WHERE password IS NULL",
		"SELECT 'pg_advisory_lock()' AS token", "SELECT count(*) FILTER (WHERE api_key IS NULL) FROM records",
	} {
		if _, err := planReadOnlyBatch(Connection{Engine: "postgres"}, q); err != nil || postgresQueryAdmission(q) != "" {
			t.Fatal(q, err)
		}
	}
}
