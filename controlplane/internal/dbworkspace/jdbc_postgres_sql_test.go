package dbworkspace

import (
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

func TestJDBCPostgresBackendBindingsPreserveSQLTokens(t *testing.T) {
	statement := "SELECT $2::text, '$1?', $$? $1$$, doc ? 'key', $1, $2 /* $3 ? */ -- $4\n"
	query, parameters, err := jdbcPostgresParameters(statement, []driver.NamedValue{
		{Ordinal: 1, Value: "私有'值"}, {Ordinal: 2, Value: "second"},
	}, false)
	expected := "SELECT ?::text, '$1?', $$? $1$$, doc ?? 'key', ?, ? /* $3 ? */ -- $4\n"
	if err != nil || query != expected || len(parameters) != 3 || string(parameters[0].Data) != "second" || string(parameters[1].Data) != "私有'值" || string(parameters[2].Data) != "second" {
		t.Fatalf("backend binding changed literal/comment/operator or argument order: %q, %v", query, err)
	}
	if query, _, err := jdbcPostgresParameters(statement, nil, false); err != nil || query != statement {
		t.Fatal("ordinary Statement SQL was rewritten")
	}
	query, _, err = jdbcPostgresParameters("SELECT '{}'::jsonb ? 'key', 'literal?'", nil, true)
	if err != nil || query != "SELECT '{}'::jsonb ?? 'key', 'literal?'" {
		t.Fatal("prepared operator escape changed literals", query, err)
	}
	for _, statement := range []string{"SELECT $0", "SELECT $2"} {
		if _, _, err := jdbcPostgresParameters(statement, []driver.NamedValue{{Ordinal: 1, Value: "one"}}, false); err == nil {
			t.Fatal("unbound backend parameter accepted")
		}
	}
}

func TestJDBCPostgresUnknownFailuresNeverBecomeSQLDiagnostics(t *testing.T) {
	failure := &jdbcworker.Failure{Result: jdbcworker.Result{Known: true, Code: "jdbc_sql_error", SQLState: "22012", Severity: "ERROR", Message: "division by zero", Position: 8}}
	var diagnostic *pgconn.PgError
	if !errors.As(postgresJDBCError(failure), &diagnostic) || diagnostic.Code != "22012" || diagnostic.Position != 8 {
		t.Fatal("native error lost its original classification")
	}
	failure.Result.Known = false
	if errors.As(postgresJDBCError(failure), &diagnostic) {
		t.Fatal("unknown execution was converted into a recoverable SQL error")
	}
}
