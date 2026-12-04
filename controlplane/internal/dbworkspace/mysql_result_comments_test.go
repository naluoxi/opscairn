package dbworkspace

import (
	"context"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

func TestMySQLCommentCancellationDoesNotDispatchSQL(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	parts, _ := mysqlStatements("SELECT id FROM items")
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	_, native, err := mysqlJDBCWindow(ctx, nil, "mysql", "app", parts[0], 0, 100, &budget)
	if err == nil || !native.Known || native.Dispatched || native.Code != "jdbc_cancelled_not_dispatched" {
		t.Fatal("cancelled metadata lookup touched a worker or lost its no-dispatch status", native, err)
	}
}

func TestMySQLCommentsDoNotIgnoreTransactionFailures(t *testing.T) {
	for _, code := range []int32{1044, 1049, 1142, 1143, 1146} {
		if !mysqlCommentUnavailable(jdbcworker.Result{Known: true, Code: "jdbc_sql_error", VendorCode: code}) {
			t.Fatal("missing object or descriptor privilege should omit optional comments", code)
		}
	}
	for _, result := range []jdbcworker.Result{
		{Known: true, Code: "jdbc_sql_error", VendorCode: 1213, SQLState: "40001"},
		{Known: true, Code: "jdbc_sql_error", VendorCode: 1205},
		{Known: true, Code: "jdbc_sql_error", SQLState: "54000"},
		{Known: false, Code: "jdbc_sql_error", VendorCode: 1142},
		{Known: true, Code: "jdbc_cancelled_not_dispatched"},
	} {
		if mysqlCommentUnavailable(result) {
			t.Fatal("transaction, budget or transport failure allowed user SQL to continue", result)
		}
	}
}

func TestMySQLResultCommentsUseOriginalColumns(t *testing.T) {
	definition := "CREATE TEMPORARY TABLE `items` (`id` int COMMENT '编号', `note` varchar(32) COMMENT '中文 <b>原值</b>')"
	comments := mysqlDefinitionComments(definition, "items")
	if comments["id"] != "编号" || comments["note"] != "中文 <b>原值</b>" || mysqlDefinitionComments(definition, "other") != nil {
		t.Fatal("temporary descriptor or exact table name was misread", comments)
	}
	source := map[mysqlCommentKey]string{{"app", "items", "id"}: "编号", {"app", "other", "id"}: "另一表编号"}
	columns := []jdbcworker.Column{
		{Name: "same", SourceSchema: "app", SourceTable: "items", SourceColumn: "id"},
		{Name: "same", SourceSchema: "app", SourceTable: "other", SourceColumn: "id"},
		{Name: "id", SourceSchema: "app", SourceTable: "items", SourceColumn: "id"},
	}
	parts, _ := mysqlStatements("SELECT a.id AS same,b.id AS same,a.id+1 AS id FROM items a JOIN other b ON a.id=b.id")
	values := mysqlResultComments(parts[0], columns, source)
	if len(values) != 3 || values[0] != "编号" || values[1] != "另一表编号" || values[2] != "" {
		t.Fatal("aliases, duplicate labels or expression acquired the wrong comment", values)
	}
	columns[0].SourceTable = "unrelated"
	if values := mysqlResultComments(parts[0], columns, source); values[0] != "" {
		t.Fatal("unmatched native origin received a comment")
	}
	for _, statement := range []string{"SELECT *,id+1 FROM items", "SELECT id FROM items UNION ALL SELECT id FROM other"} {
		parts, _ := mysqlStatements(statement)
		if values := mysqlResultComments(parts[0], columns, source); values != nil {
			t.Fatal("ambiguous expansion/set operation was guessed", statement, values)
		}
	}
}

func TestMySQLResultCommentsKeepDisplayBudget(t *testing.T) {
	result := Result{Columns: []string{"id"}}
	budget := resultBudget{bytes: 3}
	attachResultColumnComments(&result, []string{"原始注释"}, &budget)
	if result.ColumnComments != nil || budget.bytes != 3 {
		t.Fatal("optional comments consumed an unavailable result budget")
	}
	budget.bytes = 1024
	attachResultColumnComments(&result, []string{"原始注释"}, &budget)
	if len(result.ColumnComments) != 1 || result.ColumnComments[0] != "原始注释" || budget.bytes >= 1024 {
		t.Fatal("bounded comments missing or uncharged")
	}
	if resultSummary(result).ColumnComments != nil {
		t.Fatal("comments persisted outside the ephemeral result")
	}
}
