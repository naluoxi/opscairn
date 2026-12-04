package dbworkspace

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestSQLCatalogGateAtActualConnection(t *testing.T) {
	db := executionTestDatabase(t)
	schema := "sql_gate_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	role := schema + "_reader"
	password := rand.Text()
	if _, err := db.Exec("CREATE ROLE " + role + " LOGIN PASSWORD '" + password + "'; CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE; DROP ROLE " + role); err != nil {
			t.Error(err)
		}
	})
	for _, statement := range []string{
		"CREATE TABLE " + schema + ".items(id integer PRIMARY KEY,value integer)",
		"INSERT INTO " + schema + ".items VALUES(1,2),(2,3)",
		"CREATE VIEW " + schema + ".simple_view AS SELECT id,value FROM ONLY " + schema + ".items",
		"CREATE VIEW " + schema + ".inheriting_view AS SELECT id,value FROM " + schema + ".items",
		"CREATE VIEW " + schema + ".native_server_view AS SELECT pg_catalog.pg_read_file('/this-path-must-not-be-read-by-a-database-tool') AS payload",
		"CREATE TABLE " + schema + ".secret_rows(id integer,password text)",
		"INSERT INTO " + schema + ".secret_rows VALUES(1,'not-a-real-secret')",
		"GRANT USAGE,CREATE ON SCHEMA " + schema + " TO " + role,
		"GRANT SELECT ON ALL TABLES IN SCHEMA " + schema + " TO " + role,
		"ALTER VIEW " + schema + ".simple_view OWNER TO " + role,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	config, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_DATABASE_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	config.User, config.Password = role, password
	low := stdlib.OpenDB(*config)
	t.Cleanup(func() { low.Close() })
	for _, statement := range []string{
		"SELECT id,value FROM " + schema + ".items WHERE id=1",
		"SELECT a.id,count(*) FROM " + schema + ".items a JOIN " + schema + ".items b ON a.id=b.id GROUP BY a.id ORDER BY a.id",
		"SELECT count(*) FROM " + schema + ".simple_view",
		"SHOW transaction_read_only",
	} {
		result, err := independentReadOnlyQuery(context.Background(), low, statement, nil)
		if err != nil || len(result.Rows) == 0 || result.TransactionState != "rolled_back" {
			t.Fatalf("real restricted-role query %q failed: result=%+v err=%v", statement, result, err)
		}
	}
	for _, statement := range []string{
		"SELECT * FROM " + schema + ".inheriting_view",
		"SELECT password FROM " + schema + ".secret_rows",
	} {
		if result, err := independentReadOnlyQuery(context.Background(), low, statement, nil); err != nil || len(result.Rows) == 0 {
			t.Fatalf("authorized read %q: %v", statement, err)
		}
	}
	if _, err := independentReadOnlyQuery(context.Background(), low, "SELECT * FROM pg_catalog.pg_authid", nil); err == nil {
		t.Fatal("database role was not enforced")
	}
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	if _, err := session.inspectSQL(context.Background(), "SELECT payload FROM "+schema+".native_server_view"); !errors.Is(err, ErrSQLResourceScope) {
		t.Fatalf("execute preparation allowed human approval of unbound native filesystem access: %v", err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM " + schema + ".items").Scan(&count); err != nil || count != 2 {
		t.Fatal("capability inspection executed hidden user code", count, err)
	}
}

func TestExecutionSQLFactsGuardAndUnknownEffects(t *testing.T) {
	db := executionTestDatabase(t)
	schema := "sql_facts_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := db.Exec("CREATE SCHEMA " + schema + "; CREATE TABLE " + schema + ".items(id integer PRIMARY KEY,value integer); INSERT INTO " + schema + ".items VALUES(1,2)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	statement := "UPDATE " + schema + ".items SET value=3 WHERE id=1"
	facts, err := session.inspectSQL(context.Background(), statement)
	if err != nil || !facts.Automatic || len(facts.Objects) != 1 || !strings.Contains(facts.BoundSQL, "ONLY") || facts.Fingerprint == "" || len(facts.WriteBounds) != 1 || facts.WriteBounds[0].MaxRows != 1 || facts.WriteBounds[0].UniqueOID == 0 {
		t.Fatalf("bounded DML lacks actual object facts: %+v %v", facts, err)
	}
	for _, item := range []struct {
		SQL       string
		Automatic bool
		Rows      int64
	}{
		{"UPDATE " + schema + ".items SET value=4 WHERE value=2", false, 0},
		{"UPDATE " + schema + ".items SET value=4 WHERE id>=1", false, 0},
		{"DELETE FROM " + schema + ".items WHERE id IN (1,2)", true, 2},
		{"UPDATE " + schema + ".items SET value=4 WHERE id=1 AND value IS NOT NULL", true, 1},
		{"INSERT INTO " + schema + ".items VALUES(2,4),(3,5)", true, 2},
	} {
		candidate, err := session.inspectSQL(context.Background(), item.SQL)
		if err != nil || candidate.Automatic != item.Automatic || (item.Automatic && (len(candidate.WriteBounds) != 1 || candidate.WriteBounds[0].MaxRows != item.Rows)) {
			t.Fatalf("actual write range mismatch: sql=%s facts=%+v err=%v", item.SQL, candidate, err)
		}
	}
	insertSQL := "INSERT INTO " + schema + ".items VALUES(2,4),(3,5)"
	insertFacts, err := session.inspectSQL(context.Background(), insertSQL)
	if err != nil {
		t.Fatal(err)
	}
	if inserted, _, err := session.executeWithSQLFacts(context.Background(), insertSQL, insertFacts.Fingerprint); err != nil || inserted.Affected != 2 {
		t.Fatalf("finite literal INSERT lost its original SQL semantics: %+v %v", inserted, err)
	}
	result, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint)
	if err != nil || result.Affected != 1 {
		t.Fatalf("bound DML did not execute: %+v %v", result, err)
	}
	selectSQL := "SELECT value FROM " + schema + ".items WHERE id=1"
	if _, err := session.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	readFacts, err := session.inspectSQL(context.Background(), selectSQL)
	if err != nil || !readFacts.Automatic {
		t.Fatalf("ordinary read in original RW transaction lacks facts: %+v %v", readFacts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), selectSQL, readFacts.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if _, err := session.end(context.Background(), session.revision, false); err != nil {
		t.Fatal(err)
	}
	facts, err = session.inspectSQL(context.Background(), statement)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE " + schema + ".items ADD COLUMN extra integer"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed catalog consumed old fingerprint: %v", err)
	}
	if _, err := db.Exec("CREATE FUNCTION " + schema + ".trigger_effect() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW; END$$; CREATE TRIGGER effect BEFORE UPDATE ON " + schema + ".items FOR EACH ROW EXECUTE FUNCTION " + schema + ".trigger_effect()"); err != nil {
		t.Fatal(err)
	}
	facts, err = session.inspectSQL(context.Background(), statement)
	if err != nil || facts.Automatic || facts.Fingerprint == "" {
		t.Fatalf("trigger-dependent DML became automatic or unbound: %+v %v", facts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); err != nil {
		t.Fatalf("precise manually admitted DML was disabled: %v", err)
	}
	createSQL := "CREATE TABLE " + schema + ".manual_ddl(id integer)"
	facts, err = session.inspectSQL(context.Background(), createSQL)
	if err != nil || facts.Automatic || facts.Fingerprint == "" {
		t.Fatalf("manual DDL cannot be prepared: %+v %v", facts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), createSQL, facts.Fingerprint); err != nil {
		t.Fatalf("manual DDL was moved into a read-only transaction: %v", err)
	}
	dropSQL := "DROP TABLE " + schema + ".manual_ddl"
	facts, err = session.inspectSQL(context.Background(), dropSQL)
	if err != nil || facts.Automatic || facts.Fingerprint == "" || facts.BoundSQL == "" {
		t.Fatalf("precise high-risk table operation cannot be prepared: %+v %v", facts, err)
	}
	if _, err := db.Exec(dropSQL + "; " + createSQL); err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), dropSQL, facts.Fingerprint); !errors.Is(err, ErrConflict) {
		t.Fatalf("high-risk operation accepted a replaced table identity: %v", err)
	}
	facts, err = session.inspectSQL(context.Background(), dropSQL)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), dropSQL, facts.Fingerprint); err != nil {
		t.Fatalf("precise manually admitted high-risk table operation was blocked: %v", err)
	}
}

func TestSQLCatalogInspectionCannotExecuteSearchPathOperators(t *testing.T) {
	db := executionTestDatabase(t)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	schema := "sql_operator_" + suffix
	if _, err := db.Exec("CREATE SCHEMA " + schema + "; CREATE TABLE " + schema + ".items(id integer); INSERT INTO " + schema + ".items VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	for _, statement := range []string{
		"CREATE FUNCTION " + schema + ".name_eq(name,name) RETURNS boolean LANGUAGE plpgsql VOLATILE AS $$BEGIN PERFORM pg_catalog.pg_advisory_lock(" + suffix + "); RETURN true; END$$",
		"CREATE OPERATOR " + schema + ".= (LEFTARG=name,RIGHTARG=name,PROCEDURE=" + schema + ".name_eq)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	pid := executionScalar(t, session, "SELECT pg_catalog.pg_backend_pid()")
	path := schema + ",pg_catalog"
	if _, _, err := session.execute(context.Background(), "SET search_path="+path); err != nil {
		t.Fatal(err)
	}
	beforePath := executionScalar(t, session, "SHOW search_path")
	statement := "SELECT id FROM items"
	facts, err := session.inspectSQL(context.Background(), statement)
	if err != nil || !facts.Automatic {
		t.Fatalf("trusted inspection failed in a user scope: %+v %v", facts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if actual := executionScalar(t, session, "SHOW search_path"); actual != beforePath {
		t.Fatalf("inspection changed original session scope: %q", actual)
	}
	var locks int
	if err := db.QueryRow(`SELECT count(*) FROM pg_catalog.pg_locks WHERE pid=$1::integer AND locktype='advisory'`, pid).Scan(&locks); err != nil || locks != 0 {
		t.Fatalf("catalog inspection or result decoration executed an untrusted operator: locks=%d err=%v", locks, err)
	}
}

func TestControlledSQLSettingPreservesFirstTransactionQuery(t *testing.T) {
	db := executionTestDatabase(t)
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	if _, err := session.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	statement := "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY"
	facts, err := session.inspectSQL(context.Background(), statement)
	if err != nil || !facts.Automatic || facts.Fingerprint == "" {
		t.Fatalf("controlled setting lacks original-wire facts: %+v %v", facts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); err != nil {
		t.Fatalf("inspection consumed first transaction query: %v", err)
	}
	if isolation := executionScalar(t, session, "SHOW transaction_isolation"); isolation != "serializable" {
		t.Fatal("transaction isolation changed", isolation)
	}
	if readOnly := executionScalar(t, session, "SHOW transaction_read_only"); readOnly != "on" {
		t.Fatal("transaction mode changed", readOnly)
	}
	if _, err := session.end(context.Background(), session.revision, false); err != nil {
		t.Fatal(err)
	}
}

func TestSQLInspectionFailureRetainsOriginalFailedTransaction(t *testing.T) {
	db := executionTestDatabase(t)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	schema, role := "sql_failure_"+suffix, "sql_failure_role_"+suffix
	if _, err := db.Exec("CREATE ROLE " + role + "; CREATE SCHEMA " + schema + "; CREATE TABLE " + schema + ".items(id integer); GRANT USAGE ON SCHEMA " + schema + " TO " + role + "; GRANT SELECT ON " + schema + ".items TO " + role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP SCHEMA " + schema + " CASCADE; DROP ROLE " + role) })
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	if _, err := session.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"INSERT INTO " + schema + ".items VALUES(1)",
		"REVOKE SELECT ON pg_catalog.pg_class FROM PUBLIC",
		"SET ROLE " + role,
	} {
		if _, _, err := session.execute(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	revision := session.revision
	if _, err := session.inspectSQL(context.Background(), "SELECT id FROM "+schema+".items"); err == nil || !session.failed || session.lost || session.revision <= revision {
		t.Fatalf("metadata permission error lost failed transaction semantics: failed=%t lost=%t revision=%d err=%v", session.failed, session.lost, session.revision, err)
	}
	if _, err := session.end(context.Background(), session.revision, false); err != nil {
		t.Fatalf("original failed transaction could not roll back: %v", err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM " + schema + ".items").Scan(&count); err != nil || count != 0 {
		t.Fatalf("inspection failure committed pending work: count=%d err=%v", count, err)
	}
}

func TestNewSQLRelationBindsCreationNamespace(t *testing.T) {
	db := executionTestDatabase(t)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	fallback, role := "sql_create_"+suffix, "sql_creator_"+suffix
	var database string
	if err := db.QueryRow("SELECT current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE ROLE " + role + "; CREATE SCHEMA " + fallback + " AUTHORIZATION " + role + "; GRANT CREATE ON DATABASE " + sqlQuotedName(aiSQLName{Name: database}) + " TO " + role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Exec("DROP SCHEMA IF EXISTS " + role + " CASCADE; DROP SCHEMA " + fallback + " CASCADE; REVOKE CREATE ON DATABASE " + sqlQuotedName(aiSQLName{Name: database}) + " FROM " + role + "; DROP ROLE " + role)
	})
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	for _, statement := range []string{"SET ROLE " + role, "SET search_path=\"$user\"," + fallback} {
		if _, _, err := session.execute(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	statement := "CREATE TABLE target(id integer)"
	facts, err := session.inspectSQL(context.Background(), statement)
	if err != nil || facts.Automatic || len(facts.Objects) != 1 || facts.Objects[0].Kind != "new_relation" || facts.Objects[0].Schema != fallback || !strings.Contains(facts.BoundSQL, fallback+".target") {
		t.Fatalf("new target lacks its actual namespace binding: %+v %v", facts, err)
	}
	if _, err := db.Exec("CREATE SCHEMA " + role + " AUTHORIZATION " + role); err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); !errors.Is(err, ErrConflict) {
		t.Fatalf("new earlier search-path schema consumed old target approval: %v", err)
	}
	facts, err = session.inspectSQL(context.Background(), statement)
	if err != nil || facts.Objects[0].Schema != role {
		t.Fatal("new schema was not observed on re-preparation", facts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); err != nil {
		t.Fatal(err)
	}
	var oldTarget, newTarget bool
	if err := db.QueryRow(`SELECT to_regclass($1) IS NOT NULL,to_regclass($2) IS NOT NULL`, fallback+".target", role+".target").Scan(&oldTarget, &newTarget); err != nil || oldTarget || !newTarget {
		t.Fatalf("creation did not use the newly approved namespace: old=%t new=%t err=%v", oldTarget, newTarget, err)
	}
}

func TestSQLDropUsesItsOwnResolvedTarget(t *testing.T) {
	db := executionTestDatabase(t)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	first, second := "sql_drop_a_"+suffix, "sql_drop_b_"+suffix
	if _, err := db.Exec("CREATE SCHEMA " + first + "; CREATE SCHEMA " + second + "; CREATE TABLE " + first + ".same(id integer); CREATE TABLE " + second + ".same(id integer); INSERT INTO " + second + ".same VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP SCHEMA " + first + " CASCADE; DROP SCHEMA " + second + " CASCADE") })
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	if _, _, err := session.execute(context.Background(), "SET search_path="+first+",pg_catalog"); err != nil {
		t.Fatal(err)
	}
	statement := "SELECT id FROM " + second + ".same; DROP TABLE same"
	facts, err := session.inspectSQL(context.Background(), statement)
	if err != nil || !strings.Contains(facts.BoundSQL, "DROP TABLE "+first+".same") {
		t.Fatalf("unqualified DROP was rebound to the wrong same-named object: %+v %v", facts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); err != nil {
		t.Fatal(err)
	}
	var firstExists, secondExists bool
	if err := db.QueryRow(`SELECT to_regclass($1) IS NOT NULL,to_regclass($2) IS NOT NULL`, first+".same", second+".same").Scan(&firstExists, &secondExists); err != nil || firstExists || !secondExists {
		t.Fatalf("DROP affected another statement's target: first=%t second=%t err=%v", firstExists, secondExists, err)
	}
}

func TestTemporarySQLRelationKeepsOriginalSessionNamespace(t *testing.T) {
	db := executionTestDatabase(t)
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	statement := "CREATE TEMP TABLE execution_temp_guard(value integer)"
	facts, err := session.inspectSQL(context.Background(), statement)
	if err != nil || facts.Automatic || len(facts.Objects) != 1 || facts.Objects[0].Kind != "new_temporary_relation" || facts.Objects[0].Schema != "pg_temp" || !strings.Contains(facts.BoundSQL, "pg_temp.execution_temp_guard") {
		t.Fatalf("TEMP target was rebound to a persistent schema: %+v %v", facts, err)
	}
	if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); err != nil {
		t.Fatalf("CREATE TEMP lost its native namespace semantics: %v", err)
	}
	for _, statement := range []string{"INSERT INTO execution_temp_guard VALUES(7)", "SELECT value FROM execution_temp_guard"} {
		facts, err := session.inspectSQL(context.Background(), statement)
		if err != nil || !facts.Automatic {
			t.Fatalf("original connection cannot prepare its temporary relation: %+v %v", facts, err)
		}
		if _, _, err := session.executeWithSQLFacts(context.Background(), statement, facts.Fingerprint); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := independentReadOnlyQuery(context.Background(), db, "SELECT value FROM execution_temp_guard", nil); err == nil {
		t.Fatal("independent query borrowed execute's temporary namespace")
	}
}
