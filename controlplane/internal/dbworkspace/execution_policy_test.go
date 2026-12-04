package dbworkspace

import "testing"

func TestExecutionSQLCodesPreserveRiskClassification(t *testing.T) {
	for _, item := range []struct {
		sql, risk, code string
	}{
		{"SELECT 1", "read", ""},
		{"INSERT INTO items VALUES (1)", "write", "sql_write"},
		{"DELETE FROM items WHERE id=1", "write", "sql_write"},
		{"UPDATE items SET id=2", "dangerous", "sql_unconditional_update"},
		{"DELETE FROM items", "dangerous", "sql_unconditional_delete"},
		{"DROP TABLE items", "dangerous", "sql_schema_change"},
		{"BEGIN", "dangerous", "sql_statement_restricted"},
		{"SELECT pg_sleep(1)", "unknown", "sql_side_effect_unknown"},
		{"SELECT FROM", "unknown", "sql_parse_error"},
	} {
		risk, code := ClassifyExecutionSQL(item.sql)
		if risk != item.risk || code != item.code {
			t.Errorf("%q: risk=%s code=%s", item.sql, risk, code)
		}
	}
}

func TestExecutionSQLConstantPredicatesAreNotBoundedWrites(t *testing.T) {
	for _, item := range []struct {
		where     string
		dangerous bool
	}{
		{"true", true},
		{"NOT false", true},
		{"1=1", true},
		{"1.0=1.0", true},
		{"'a'='a'", true},
		{"true=true", true},
		{"0=0", true},
		{"-1=-1", true},
		{"2>1", true},
		{"1<=2", true},
		{"1<>2", true},
		{"NOT (1<>1)", true},
		{"true AND 1=1", true},
		{"id=1 OR true", true},
		{"id=1 OR (2>=1 AND NOT false)", true},
		{"false", false},
		{"1=2", false},
		{"id=1", false},
		{"id=1 AND true", false},
		{"id=1 OR false", false},
	} {
		for _, verb := range []struct {
			prefix, code string
		}{
			{"UPDATE items SET value=0 WHERE ", "sql_unconditional_update"},
			{"DELETE FROM items WHERE ", "sql_unconditional_delete"},
		} {
			statement := verb.prefix + item.where
			risk, code := ClassifyExecutionSQL(statement)
			wantRisk, wantCode := "write", "sql_write"
			if item.dangerous {
				wantRisk, wantCode = "dangerous", verb.code
			}
			if risk != wantRisk || code != wantCode {
				t.Errorf("%q: risk=%s code=%s, want %s %s", statement, risk, code, wantRisk, wantCode)
			}
		}
	}
}

func TestExecutionSQLPredicateSubsetPreservesCommonWrites(t *testing.T) {
	for _, predicate := range []string{
		"id=1",
		"1=id",
		"id<>1",
		"id>=1",
		"1<=id",
		"id>=1 AND id<10",
		"items.id=1 AND category='ready'",
		"id IN (1,2,3)",
		"category IN ('ready','pending')",
		"id BETWEEN 1 AND 10",
		"id=1 OR id=2",
		"id=1 OR id IN (2,3)",
		"(items.id=1 OR items.id=2) AND category='ready'",
		"id=1 OR false",
		"false OR id=1",
		"id=1 AND true",
		"flag=true",
		"flag IN (true)",
		"flag=false OR flag=false",
	} {
		for _, prefix := range []string{"UPDATE items SET value=0 WHERE ", "DELETE FROM items WHERE "} {
			statement := prefix + predicate
			if risk, code := ClassifyExecutionSQL(statement); risk != "write" || code != "sql_write" {
				t.Errorf("supported predicate %q: risk=%s code=%s", statement, risk, code)
			}
		}
	}
}

func TestExecutionSQLUnresolvedPredicatesCannotBecomeOrdinaryWrites(t *testing.T) {
	for _, predicate := range []string{
		"true IS TRUE",
		"COALESCE(NULL, true)",
		"EXISTS (SELECT 1)",
		"1+1=2",
		"id=id",
		"id>=0 OR id<0",
		"id<>1 OR id=1",
		"flag IN (true,false)",
		"flag=true OR flag=false",
		"flag>=false",
		"flag BETWEEN false AND true",
		"NOT (id<>id)",
		"'true'::boolean",
		"CASE WHEN true THEN true ELSE false END",
		"id IS NOT NULL",
		"NULL=NULL",
		"id NOT IN (1,2)",
		"id IN (SELECT id FROM other_items)",
		"id=1 OR category='ready'",
		"id>=1 OR id=0",
		"id=1 AND COALESCE(NULL,true)",
		"id=1 OR (1+1=2)",
		"id OPERATOR(public.=) 1",
	} {
		for _, prefix := range []string{"UPDATE items SET value=0 WHERE ", "DELETE FROM items WHERE "} {
			statement := prefix + predicate
			if risk, code := ClassifyExecutionSQL(statement); risk != "unknown" || code != "sql_predicate_unresolved" {
				t.Errorf("unresolved predicate %q: risk=%s code=%s", statement, risk, code)
			}
		}
	}
}

func TestExecutionSQLRequiresReviewForReadsInReadWriteTransactions(t *testing.T) {
	for _, statement := range []string{
		"SELECT 1",
		"SELECT * FROM effect_view",
		"SELECT 1 OPERATOR(public.+) 2",
		"SELECT 'x'::public.effect_type",
		"SHOW application_name",
		"SELECT 1; SELECT 2",
		"UPDATE items SET value=1 WHERE id=1; SELECT * FROM effect_view",
	} {
		risk, code := ClassifyExecutionSQLInTransaction(statement, true)
		if risk != "unknown" || code != "sql_transaction_read_unprotected" {
			t.Errorf("%q: risk=%s code=%s", statement, risk, code)
		}
	}
	for _, statement := range []string{"SELECT 1", "SELECT * FROM effect_view", "SHOW application_name"} {
		risk, code := ClassifyExecutionSQLInTransaction(statement, false)
		if risk != "read" || code != "" {
			t.Errorf("outside transaction %q: risk=%s code=%s", statement, risk, code)
		}
		if !readOnlySQL(statement) {
			t.Errorf("human read classification changed: %q", statement)
		}
	}
}

func TestExecutionSQLInsertOnlyUnwrapsItsQuery(t *testing.T) {
	for _, statement := range []string{
		"INSERT INTO items VALUES (1)",
		"INSERT INTO items VALUES (1), (2)",
		"INSERT INTO items DEFAULT VALUES",
	} {
		risk, code := ClassifyExecutionSQL(statement)
		if risk != "write" || code != "sql_write" {
			t.Errorf("%q: risk=%s code=%s", statement, risk, code)
		}
		if readOnlySQL(statement) {
			t.Errorf("INSERT became a human read: %q", statement)
		}
	}
	for _, statement := range []string{
		"INSERT INTO items VALUES (side_effect())",
		"INSERT INTO items SELECT 1",
		"INSERT INTO items SELECT side_effect()",
		"INSERT INTO items VALUES ((SELECT value FROM effect_view))",
		"INSERT INTO items VALUES (nextval('item_seq'))",
		"INSERT INTO items VALUES (1) RETURNING side_effect()",
		"WITH changed AS (DELETE FROM other_items RETURNING id) INSERT INTO items SELECT id FROM changed",
		"INSERT INTO items SELECT * FROM other_items FOR UPDATE",
	} {
		risk, code := ClassifyExecutionSQL(statement)
		if risk != "unknown" || code != "sql_side_effect_unknown" {
			t.Errorf("%q: risk=%s code=%s", statement, risk, code)
		}
	}
}
