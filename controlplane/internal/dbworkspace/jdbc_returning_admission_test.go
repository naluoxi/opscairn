package dbworkspace

import "testing"

func TestJDBCReturningAdmissionRetainsOtherPrerequisites(t *testing.T) {
	for _, full := range []bool{false, true} {
		for _, statement := range []string{
			"INSERT INTO items(value) VALUES(1) RETURNING value",
			"UPDATE items SET value=2 WHERE id=1 RETURNING id,value",
			"DELETE FROM items WHERE id=1 RETURNING id",
		} {
			if code := ExecutionSQLAdmissionForTransport("postgres", "postgresql-42.7.14", statement, full); code != "" {
				t.Fatal("JDBC RETURNING was not admitted", full, statement, code)
			}
			if code := ExecutionSQLAdmissionForTransport("postgres", "", statement, full); code != "sql_returning_unsupported" {
				t.Fatal("legacy native gate changed", code)
			}
			if code := postgresQueryAdmission(statement); code != "invalid_query_sql" {
				t.Fatal("independent query gate changed", code)
			}
		}
		if code := ExecutionSQLAdmissionForTransport("postgres", "postgresql-42.7.14", "BEGIN; UPDATE items SET value=2 RETURNING id", full); code != "sql_transaction_tool_required" {
			t.Fatal("RETURNING bypassed managed transaction control", code)
		}
	}
	if code := ExecutionSQLAdmissionForTransport("postgres", "postgresql-42.7.14", "UPDATE items SET value=2 RETURNING password", false); code != "" {
		t.Fatal("authorized RETURNING projection rejected by column name", code)
	}
}
