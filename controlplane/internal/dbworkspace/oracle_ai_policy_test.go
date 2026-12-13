package dbworkspace

import "testing"

func TestOracleQueryKeepsNativeReadOnlyCapabilityBoundary(t *testing.T) {
	for _, statement := range []string{
		"SELECT 42 AS answer, '中文;@password' AS literal FROM SYS.DUAL",
		"SELECT DUMMY FROM SYS.DUAL",
		`SELECT "DUMMY" FROM "SYS"."DUAL"`,
		"SELECT OWNER,OBJECT_NAME,OBJECT_TYPE FROM SYS.ALL_OBJECTS WHERE OWNER='JDBC_USER' ORDER BY OBJECT_NAME",
		"SELECT COLUMN_NAME,DATA_TYPE FROM SYS.ALL_TAB_COLUMNS WHERE TABLE_NAME='META_ITEMS'",
		"SELECT PASSWORD FROM SECRET_PROBE",
		"SELECT * FROM orders", "SELECT t.* FROM orders t",
		"SELECT ID FROM META_ITEMS",
		"SELECT DUMMY FROM DUAL",
		"SELECT ID,VALUE FROM JDBC_USER.META_ITEMS_VIEW",
		"SELECT a.ID,b.VALUE FROM META_ITEMS a JOIN META_ITEMS b ON a.ID=b.ID",
		"WITH c AS (SELECT ID FROM META_ITEMS) SELECT ID FROM c",
		"WITH c AS (SELECT DUMMY FROM SYS.DUAL) SELECT DUMMY FROM c",
		"SELECT ID,(SELECT VALUE FROM META_ITEMS WHERE ID=1) AS V FROM META_ITEMS",
		"SELECT COUNT(*) AS N FROM META_ITEMS",
		"SELECT COUNTED_EFFECT(0) AS V FROM META_ITEMS WHERE ID=1",
	} {
		if _, code := oracleQueryPlan(statement); code != "" {
			t.Errorf("covered built-in catalog query rejected: %s: %s", statement, code)
		}
		if code := QuerySQLAdmissionForEngine("oracle", statement); code != "" {
			t.Errorf("Oracle query product admission rejected covered query: %s: %s", statement, code)
		}
	}
	for _, statement := range []string{
		"SELECT ID FROM META_ITEMS FOR UPDATE",
		"UPDATE META_ITEMS SET VALUE=1",
		"SET TRANSACTION READ WRITE",
		"BEGIN NULL; END;",
		"SELECT ID FROM META_ITEMS; DELETE FROM META_ITEMS",
		"SELECT ID FROM META_ITEMS@REMOTE",
		"SELECT DUMMY FROM SYS.DUAL@REMOTE",
		"SELECT DUMMY FROM SYS.DUAL FOR UPDATE",
		"SELECT DUMMY FROM SYS.DUAL UNION ALL SELECT DUMMY FROM SYS.DUAL",
		"SELECT (SELECT evil FROM SYS.DUAL) FROM SYS.DUAL",
		"SELECT evil FROM SYS.DUAL",
		"SELECT evil() FROM SYS.DUAL",
		"SELECT pkg.evil FROM SYS.DUAL",
		"SELECT OWNER() FROM SYS.ALL_OBJECTS",
		"SELECT COUNT(*) FROM SYS.ALL_OBJECTS",
		"SELECT seq.NEXTVAL FROM SYS.DUAL",
		"SELECT DATA_DEFAULT FROM SYS.ALL_TAB_COLUMNS",
		"SELECT * FROM SYS.ALL_TAB_COLUMNS",
		"SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL",
		"SELECT XMLTYPE('<x/>') FROM SYS.DUAL",
		`SELECT DUMMY FROM SYS."dual"`,
		"SELECT DUMMY FROM SYS.DUAL; DELETE FROM META_ITEMS",
	} {
		if _, code := oracleQueryPlan(statement); code == "" {
			t.Errorf("unproved Oracle read became an independent query: %s", statement)
		}
	}
}

func TestOracleExecutionRetainsApprovalAndLifecycleBoundaries(t *testing.T) {
	for _, statement := range []string{
		"SELECT PASSWORD FROM ACCOUNTS", "SELECT * FROM orders", "SELECT t.* FROM orders t",
		"SELECT ID,VALUE FROM META_ITEMS",
		"SELECT 'password;@remote' AS text FROM SYS.DUAL",
		"UPDATE META_ITEMS SET VALUE='approved' WHERE ID=1",
		"CREATE TABLE AI_ITEMS(ID NUMBER)",
		"DELETE FROM META_ITEMS WHERE ID=1",
	} {
		if code := oracleAIAdmission(statement, false); code != "" {
			t.Errorf("ordinary explicit execution rejected: %s: %s", statement, code)
		}
		if code := ExecutionSQLAdmissionForEngine("oracle", statement); code != "" {
			t.Errorf("Oracle execution product admission rejected ordinary SQL: %s: %s", statement, code)
		}
		if classification, _ := ClassifyAIExecutionSQLForEngine("oracle", statement, true); classification != "unknown" {
			t.Errorf("Oracle execution acquired unproved automatic effects: %s", statement)
		}
	}
	for _, statement := range []string{"COMMIT", "ROLLBACK", "BEGIN NULL; END;", "SET TRANSACTION READ ONLY"} {
		if code := oracleAIAdmission(statement, true); code == "" {
			t.Errorf("Full bypassed managed Oracle lifecycle: %s", statement)
		}
	}
	for _, statement := range []string{"SELECT * FROM SYS.ALL_TABLES", "SELECT SPARE4 FROM SYS.USER$", "SELECT ID FROM META_ITEMS@REMOTE"} {
		if code := oracleAIAdmission(statement, false); code == "" {
			t.Errorf("uncovered catalog/scope boundary admitted: %s", statement)
		}
		if code := oracleAIAdmission(statement, true); code != "" {
			t.Errorf("Full gained a content-risk gate: %s: %s", statement, code)
		}
		if code := FullAccessSQLAdmissionForEngine("oracle", statement); code != "" {
			t.Errorf("Oracle Full product admission gained a content-risk gate: %s: %s", statement, code)
		}
	}
}

func TestOracleCommentExecutionAdmissionKeepsQueryAndControlBoundaries(t *testing.T) {
	modes := []struct {
		name string
		full bool
	}{
		{"request_approval", false},
		{"approve_for_me", false},
		{"full_access", true},
	}
	for _, statement := range []string{
		`COMMENT ON COLUMN APP.ITEMS.NOTE IS '中文;备注'`,
		`COMMENT ON TABLE APP.ITEMS IS '表注释'`,
		`COMMENT ON COLUMN APP.ITEMS.NOTE IS ''`,
	} {
		for _, mode := range modes {
			if code := ExecutionSQLAdmissionForTransport("oracle", "oracle-23.26.3.0.0", statement, mode.full); code != "" {
				t.Errorf("%s comment execution capability rejected: %s", mode.name, code)
			}
		}
		if code := QuerySQLAdmissionForEngine("oracle", statement); code != "sql_query_capability_unavailable" {
			t.Errorf("comment DDL entered independent query: %q", code)
		}
		if classification, _ := ClassifyAIExecutionSQLForEngine("oracle", statement, true); classification != "unknown" {
			t.Fatal("comment capability falsely established automatic-effect facts")
		}
	}
	for _, statement := range []string{"COMMIT COMMENT 'note'", "BEGIN NULL; END;", "EXECUTE IMMEDIATE 'COMMENT ON TABLE APP.ITEMS IS ''note'''"} {
		for _, mode := range modes {
			if code := ExecutionSQLAdmissionForTransport("oracle", "oracle-23.26.3.0.0", statement, mode.full); code == "" {
				t.Errorf("%s comment support admitted unmanaged control: %s", mode.name, statement)
			}
		}
	}
}
