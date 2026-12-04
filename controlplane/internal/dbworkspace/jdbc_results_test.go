package dbworkspace

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

func TestJDBCResultPreservesNullEmptyBinaryAndBounds(t *testing.T) {
	native := jdbcworker.Result{
		Code: "ok", Known: true, Affected: -1,
		Columns: []jdbcworker.Column{{Name: "N"}, {Name: "E"}, {Name: "B"}, {Name: "T"}},
		Rows: [][]jdbcworker.Cell{{
			{Kind: jdbcworker.Null},
			{Kind: jdbcworker.Text, Data: []byte{}},
			{Kind: jdbcworker.Binary, Data: []byte{0, 255, 1}},
			{Kind: jdbcworker.Text, Data: []byte("中文"), Truncated: true},
		}},
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	r, err := collectJDBC(native, &budget)
	if err != nil || len(r.Rows) != 1 || r.Rows[0][0] != nil || r.Rows[0][1] == nil || *r.Rows[0][1] != "" || *r.Rows[0][2] != "base64:AP8B" || *r.Rows[0][3] != "中文" || !r.Truncated {
		t.Fatal("JDBC cell semantics lost", err)
	}
	if r.TransactionState != "" || r.CommandTag != "" {
		t.Fatal("inferred native state or command tag")
	}
	native.Rows[0][2].Data = []byte(strings.Repeat("z", MaxCellBytes))
	budget = resultBudget{rows: MaxRows, bytes: MaxBytes}
	r, err = collectJDBC(native, &budget)
	if err != nil || len(*r.Rows[0][2]) > MaxCellBytes || !r.Truncated {
		t.Fatal("encoded binary cell exceeded cap")
	}
	if _, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*r.Rows[0][2], "base64:")); err != nil {
		t.Fatal("truncated binary is not decodable")
	}
}

func TestJDBCResultsShareEncodedBudgetAndKeepNativeAffected(t *testing.T) {
	native := jdbcworker.Result{Code: "ok", Known: true, Affected: 9,
		Columns: []jdbcworker.Column{{Name: "V"}}, Rows: [][]jdbcworker.Cell{{{Kind: jdbcworker.Text, Data: []byte("\"\n")}}},
	}
	budget := resultBudget{rows: 1, bytes: 32}
	first, err := collectJDBC(native, &budget)
	if err != nil || len(first.Rows) != 1 || first.Affected != 9 {
		t.Fatal("first result missing")
	}
	second, err := collectJDBC(native, &budget)
	if err != nil || len(second.Rows) != 0 || !second.Truncated || second.Affected != 9 {
		t.Fatal("shared row budget or affected count changed")
	}
	budget = resultBudget{rows: 10, bytes: 5}
	r, err := collectJDBC(native, &budget)
	if err != nil || len(r.Rows) != 0 || !r.Truncated || r.Affected != 9 {
		t.Fatal("encoded byte budget ignored")
	}
}

func TestJDBCReadFailureIsNotNullOrSuccessfulPrefix(t *testing.T) {
	native := jdbcworker.Result{Code: "ok", Known: true, Columns: []jdbcworker.Column{{Name: "V"}},
		Rows: [][]jdbcworker.Cell{{{Kind: jdbcworker.Text, Data: []byte("prefix"), ReadError: true}}},
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	r, err := collectJDBC(native, &budget)
	if !errors.Is(err, errJDBCCellRead) || len(r.Rows) != 0 || r.ErrorCode != "jdbc_value_read_error" {
		t.Fatal("read failure became successful data")
	}
	budget = resultBudget{rows: 0, bytes: 0}
	if _, err = collectJDBC(native, &budget); !errors.Is(err, errJDBCCellRead) {
		t.Fatal("display cap hid a native read failure")
	}
	native.Rows[0] = nil
	budget = resultBudget{rows: MaxRows, bytes: MaxBytes}
	if _, err = collectJDBC(native, &budget); !errors.Is(err, jdbcworker.ErrProtocol) {
		t.Fatal("malformed row accepted")
	}
}

func TestJDBCOracleErrorRetainsNativeCodeAndDoesNotInventCode(t *testing.T) {
	for _, test := range []struct {
		native jdbcworker.Result
		code   string
	}{
		{jdbcworker.Result{Code: "jdbc_sql_error", Known: true, VendorCode: 904, Message: "native diagnostic"}, "ORA-00904"},
		{jdbcworker.Result{Code: "jdbc_sql_error", Known: true, SQLState: "54000", Message: "application bound"}, "jdbc_sql_error"},
		{jdbcworker.Result{Code: "jdbc_connection_lost", Known: false}, "jdbc_connection_lost"},
	} {
		var result Result
		if !jdbcOracleError(&result, &jdbcworker.Failure{Result: test.native}) || result.ErrorCode != test.code {
			t.Fatal("native/application error distinction lost")
		}
	}
}

func TestPostgresJDBCCountsComeFromCommandsAndDiagnosticsStayNative(t *testing.T) {
	for _, test := range []struct {
		statement string
		affected  int64
		rows      bool
		updated   string
	}{
		{"UPDATE sample SET value=value+1", 600, false, "600"},
		{"UPDATE sample SET value=value+1 RETURNING id", -1, true, "0"},
		{"SELECT id FROM sample", -1, true, "0"},
	} {
		native := jdbcworker.Result{Code: "ok", Known: true, Affected: test.affected, TransactionState: "OPEN"}
		if test.rows {
			native.Columns = []jdbcworker.Column{{Name: "id"}}
			for i := 0; i < 100; i++ {
				native.Rows = append(native.Rows, []jdbcworker.Cell{{Kind: jdbcworker.Text, Data: []byte("1")}})
			}
		}
		budget := resultBudget{rows: 100, bytes: MaxBytes}
		result, err := postgresJDBCResult(native, test.statement, &budget)
		if err != nil || result.UpdateCountReported != (test.affected >= 0) || reportedUpdatedRows(result) != test.updated || result.CommandTag != "" {
			t.Fatalf("command count replaced by displayed rows for %q: %+v, %v", test.statement, result, err)
		}
		if result.TransactionState != "active" || !result.Paged {
			t.Fatal("original transaction or paging state lost")
		}
	}
	native := jdbcworker.Result{
		Code: "jdbc_sql_error", Known: true, Affected: -1, TransactionState: "FAILED",
		SQLState: "23505", Message: "duplicate key", Severity: "ERROR", Detail: "private value", Hint: "choose another", Position: 7,
	}
	budget := resultBudget{rows: 100, bytes: MaxBytes}
	result, err := postgresJDBCResult(native, "INSERT INTO sample VALUES(1)", &budget)
	if err != nil || result.TransactionState != "failed" || result.ErrorCode != "23505" || result.ErrorSeverity != "ERROR" || result.ErrorDetail != native.Detail || result.ErrorHint != native.Hint || result.ErrorPosition != 7 {
		t.Fatal("native failed transaction diagnostics lost", err)
	}
}
