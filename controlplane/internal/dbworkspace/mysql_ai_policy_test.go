package dbworkspace

import (
	"context"
	"errors"
	"testing"
)

func TestMySQLExecutionModesKeepDialectAndCapabilityBoundaries(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb"} {
		for _, statement := range []string{
			"SELECT 1", "UPDATE `items` SET `value`=`value`+1 WHERE id=1",
			"INSERT INTO items(id,value) VALUES(1,2)", "CREATE TABLE items(id int)",
			"SELECT * FROM items", "SELECT value FROM items", "UPDATE items SET password=NULL WHERE id=1",
		} {
			if code := ExecutionSQLAdmissionForEngine(engine, statement); code != "" {
				t.Errorf("supported MySQL statement rejected: %s %s", statement, code)
			}
		}
		for _, statement := range []string{"BEGIN", "COMMIT", "ROLLBACK", "SET autocommit=0", "USE other"} {
			if code := FullAccessSQLAdmissionForEngine(engine, statement); code != "sql_transaction_tool_required" {
				t.Errorf("managed lifecycle bypassed: %s %s", statement, code)
			}
		}
		for _, statement := range []string{"SELECT unknown_effect()", "SELECT * FROM items; UPDATE items SET value=2 WHERE id=1"} {
			if code := ExecutionSQLAdmissionForEngine(engine, statement); code != "sql_query_capability_unavailable" {
				t.Errorf("uncovered or mixed read acquired table-read capability: %s %s", statement, code)
			}
			if code := FullAccessSQLAdmissionForEngine(engine, statement); code != "" {
				t.Errorf("Full acquired an effect-risk admission gate: %s %s", statement, code)
			}
		}
		for _, statement := range []string{"SELECT LOAD_FILE('/tmp/sample')", "CREATE USER 'sample'@'localhost' IDENTIFIED BY 'fixture'", "SELECT * FROM mysql.user"} {
			if code := ExecutionSQLAdmissionForEngine(engine, statement); code != "sql_resource_scope_unavailable" {
				t.Errorf("server scope was not enforced: %s %s", statement, code)
			}
		}
		for _, statement := range []string{"SELECT @@wsrep_sst_auth", "SELECT @@some_password"} {
			if code := ExecutionSQLAdmissionForEngine(engine, statement); code != "" {
				t.Errorf("variable read rejected: %s %s", statement, code)
			}
		}
		if code := QuerySQLAdmissionForEngine(engine, "SELECT @@wsrep_sst_auth"); code != "" {
			t.Fatal("independent variable read rejected", code)
		}
	}
}

func TestMySQLExecutionExplicitDatabaseScope(t *testing.T) {
	for _, statement := range []string{
		"UPDATE other.items SET value=1 WHERE id=1", "CREATE TABLE other.items(id int)",
		"RENAME TABLE items TO other.items", "GRANT SELECT ON *.* TO 'reader'@'%'",
		"GRANT SELECT ON other.* TO 'reader'@'%'", "REVOKE SELECT ON other.items FROM 'reader'@'%'",
	} {
		if mysqlAIResourceScope(statement, "acceptance") {
			t.Errorf("explicit target outside the saved database accepted: %s", statement)
		}
	}
	for _, statement := range []string{
		"UPDATE items SET value=1 WHERE id=1", "UPDATE acceptance.items SET value=1 WHERE id=1",
		"GRANT SELECT ON acceptance.* TO 'reader'@'%'",
	} {
		if !mysqlAIResourceScope(statement, "acceptance") {
			t.Errorf("original database target rejected: %s", statement)
		}
	}
}

func TestMySQLOriginalReadRefusesImplicitSystemDatabase(t *testing.T) {
	for _, database := range []string{"mysql", "sys", "information_schema", "performance_schema"} {
		_, guard, err := (&executionDatabaseSession{}).mySQLReadFacts(context.Background(), "SELECT id FROM items", ExecutionSQLFacts{Database: database})
		if !errors.Is(err, ErrSQLResourceScope) || guard != nil {
			t.Fatal("unqualified system-database read reached object pinning", database, err)
		}
	}
}
