package dbworkspace

import "testing"

func TestOracleNativeSyntaxBoundaries(t *testing.T) {
	parts, err := oracleStatements("SELECT q'[中文;不分割]' AS value FROM dual; UPDATE test SET value='中;文' WHERE id=1;")
	if err != nil || len(parts) != 2 || !parts[0].Query || parts[1].Label != "UPDATE" || parts[0].SQL != "SELECT q'[中文;不分割]' AS value FROM dual" {
		t.Fatalf("native Oracle split failed: %v", err)
	}
	for _, sql := range []string{
		"BEGIN COMMIT; UPDATE test SET value=1; COMMIT; END;",
		"DECLARE PRAGMA AUTONOMOUS_TRANSACTION; BEGIN UPDATE test SET value=1; COMMIT; END;",
		"COMMIT", "ROLLBACK", "ALTER SESSION SET CURRENT_SCHEMA=another", "CALL another.procedure()",
		"WITH FUNCTION effect RETURN NUMBER IS BEGIN COMMIT; RETURN 1; END; SELECT effect() FROM dual",
	} {
		parts, err := oracleStatements(sql)
		if err != nil {
			continue // Unsupported syntax also remains unavailable, never PG fallback.
		}
		for _, part := range parts {
			if !part.Denied {
				t.Fatal("unmanaged procedural/session control admitted", sql)
			}
		}
	}
	if _, err := oracleStatements("SET AUTOCOMMIT ON; SELECT 1 FROM dual"); err == nil {
		t.Fatal("SQL*Plus commands silently ignored")
	}
	for _, sql := range []string{"SELECT 1 FROM dual SELECT 2 FROM dual", "SELECT 1 FROM dual /* ; */ SELECT 2 FROM dual"} {
		if _, err := oracleStatements(sql); err == nil {
			t.Fatal("missing delimiter was converted into valid separate statements")
		}
	}
}

func TestOracleDDLScriptDelimiters(t *testing.T) {
	statement := "CREATE TABLE otx_1794730822689533179 (id NUMBER PRIMARY KEY,value VARCHAR2(50)); INSERT INTO otx_1794730822689533179 VALUES(1,'中文;保留');"
	parts, err := oracleStatements(statement)
	if err != nil || len(parts) != 2 || parts[0].Denied || parts[1].Denied || !parts[0].DDL || parts[1].Label != "INSERT" {
		t.Fatal("Oracle DDL consumed script separator", err)
	}
	if parts[0].SQL != "CREATE TABLE otx_1794730822689533179 (id NUMBER PRIMARY KEY,value VARCHAR2(50))" || parts[1].SQL != "INSERT INTO otx_1794730822689533179 VALUES(1,'中文;保留')" {
		t.Fatal("Oracle delimiter handling changed statement contents")
	}
}

func TestOracleManualDDLSyntax(t *testing.T) {
	for _, statement := range []string{"ALTER TABLE otx_1794730888990483453 ADD note VARCHAR2(10)", "ALTER TABLE otx_1794730888990483453 ADD (note VARCHAR2(10))", "ALTER TABLE otx_1794730888990483453 ADD note VARCHAR2(10);", "DROP TABLE otx_1794730888990483453 PURGE", "DROP TABLE otx_1794730888990483453 PURGE;"} {
		parts, err := oracleStatements(statement)
		if err != nil || len(parts) != 1 || parts[0].Denied || !parts[0].DDL {
			t.Fatal("Oracle DDL requires a parser-only delimiter", statement, err)
		}
	}
}

func TestOracleCommentDDLPlanPreservesText(t *testing.T) {
	for _, statement := range []string{
		`COMMENT ON COLUMN APP.ITEMS.NOTE IS '中文; ''引号'''`,
		`COMMENT ON COLUMN "Mixed Schema"."Quoted Table"."中文列" IS '引用字段'`,
		`COMMENT ON TABLE "Mixed Schema"."Quoted Table" IS '表; ''注释'''`,
		`COMMENT ON COLUMN APP.ITEMS.NOTE IS ''`,
		`COMMENT ON TABLE APP.ITEMS IS ''`,
	} {
		for _, delimiter := range []string{"", ";"} {
			input := statement + delimiter
			parts, err := oracleStatements(input)
			if err != nil || len(parts) != 1 {
				t.Fatalf("Oracle comment parse failed: %q: %v", input, err)
			}
			part := parts[0]
			if part.Denied || !part.DDL || part.Query || part.Control != "" || part.SQL != statement {
				t.Fatalf("comment lost its DDL boundary or exact text: %q: %+v", input, part)
			}
			plan, err := oraclePlan(input)
			if err != nil || plan.HasControls || len(plan.Steps) != 1 || plan.Steps[0].Kind != "sql" || plan.Steps[0].SQL != statement {
				t.Fatalf("manual comment plan is not an ordinary executable SQL step: %q: %v", input, err)
			}
		}
	}
}

func TestOracleCommentDDLScriptOrder(t *testing.T) {
	statements := []string{
		`UPDATE APP.ITEMS SET NOTE='before;中文' WHERE ID=1`,
		`COMMENT ON COLUMN APP.ITEMS.NOTE IS '备注;不拆分'`,
		`COMMENT ON TABLE APP.ITEMS IS ''`,
		`SELECT ID,NOTE FROM APP.ITEMS ORDER BY ID`,
	}
	input := statements[0] + ";\n" + statements[1] + ";\n" + statements[2] + ";\n" + statements[3] + ";"
	parts, err := oracleStatements(input)
	if err != nil || len(parts) != len(statements) {
		t.Fatal("comment script boundaries changed", err)
	}
	plan, err := oraclePlan(input)
	if err != nil || plan.HasControls || len(plan.Steps) != len(statements) {
		t.Fatal("comment script was treated as lifecycle control", err)
	}
	for index, statement := range statements {
		if parts[index].Denied || parts[index].DDL != (index == 1 || index == 2) || parts[index].SQL != statement ||
			plan.Steps[index].Kind != "sql" || plan.Steps[index].SQL != statement {
			t.Fatalf("script order, exact text or DDL flag changed at %d", index)
		}
	}
}

func TestOracleNativeControlPlan(t *testing.T) {
	for _, tc := range []struct{ sql, kind string }{
		{"COMMIT", "commit"}, {"COMMIT WORK;", "commit"},
		{"ROLLBACK", "rollback"}, {"ROLLBACK WORK", "rollback"},
		{"COMMIT COMMENT 'note'", "unsupported"}, {"COMMIT WRITE NOWAIT", "unsupported"},
		{"COMMIT FORCE 'x'", "unsupported"}, {"ROLLBACK TO SAVEPOINT sp1", "unsupported"},
		{"BEGIN COMMIT; END;", "unsupported"}, {"SET TRANSACTION READ ONLY", "unsupported"},
	} {
		plan, err := oraclePlan(tc.sql)
		if err != nil || !plan.HasControls || len(plan.Steps) != 1 || plan.Steps[0].Kind != tc.kind {
			t.Fatal("Oracle lifecycle control misclassified", tc.sql, err)
		}
	}
	plan, err := oraclePlan("SELECT q'[中;文]' FROM SYS.DUAL; COMMIT; SELECT 2 FROM SYS.DUAL;")
	if err != nil || !plan.HasControls || len(plan.Steps) != 3 || plan.Steps[1].Kind != "commit" || plan.Steps[0].SQL != "SELECT q'[中;文]' FROM SYS.DUAL" {
		t.Fatal("Oracle native script lost original SQL or control order", err)
	}
}
