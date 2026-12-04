package dbworkspace

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

type sampleRows struct {
	data   [][][]byte
	offset int
	err    error
}

func (r *sampleRows) Columns() ([]string, error) { return []string{"value"}, nil }
func (r *sampleRows) Next() bool {
	r.offset++
	return r.offset <= len(r.data)
}
func (r *sampleRows) Scan(destinations ...any) error {
	for i, value := range r.data[r.offset-1] {
		*destinations[i].(*sql.RawBytes) = value
	}
	return nil
}
func (r *sampleRows) Err() error   { return r.err }
func (r *sampleRows) Close() error { return nil }

func TestResultBounds(t *testing.T) {
	oversized := []byte(strings.Repeat("x", 100000))
	invalidUTF8 := []byte(strings.Repeat("\xff", MaxCellBytes))
	for name, cell := range map[string][]byte{"ascii": oversized, "invalid UTF8": invalidUTF8} {
		t.Run(name, func(t *testing.T) {
			result, err := collect(&sampleRows{data: [][][]byte{{cell}}})
			if err != nil || !result.Truncated || len(result.Rows) != 1 {
				t.Fatal("expected bounded, marked cell")
			}
			value := *result.Rows[0][0]
			if len(value) > MaxCellBytes || !utf8.ValidString(value) {
				t.Fatal("cell violated length or UTF8 boundary")
			}
		})
	}
	many := make([][][]byte, 1000)
	for i := range many {
		many[i] = [][]byte{[]byte("row")}
	}
	result, err := collect(&sampleRows{data: many})
	if err != nil || len(result.Rows) != MaxRows || !result.Truncated {
		t.Fatal("row limit failed")
	}
	large := make([][][]byte, 100)
	for i := range large {
		large[i] = [][]byte{[]byte(strings.Repeat("\x00", MaxCellBytes))}
	}
	result, err = collect(&sampleRows{data: large})
	if err != nil || len(result.Rows) >= 100 || !result.Truncated {
		t.Fatal("encoded byte limit failed")
	}
	result, err = collect(&sampleRows{data: [][][]byte{{nil}, {[]byte("")}}})
	if err != nil || result.Rows[0][0] != nil || result.Rows[1][0] == nil {
		t.Fatal("NULL and empty value conflated")
	}
	failure := errors.New("stream failure")
	if _, err := collect(&sampleRows{err: failure}); !errors.Is(err, failure) {
		t.Fatal("stream error hidden")
	}
}

func TestResultBudgetSharedAcrossStatements(t *testing.T) {
	budget := resultBudget{rows: 1, bytes: MaxBytes}
	first, err := collectBounded(&sampleRows{data: [][][]byte{{[]byte("first")}}}, &budget)
	if err != nil || len(first.Rows) != 1 || first.Truncated {
		t.Fatal("first result not collected", err)
	}
	second, err := collectBounded(&sampleRows{data: [][][]byte{{[]byte("second")}}}, &budget)
	if err != nil || len(second.Rows) != 0 || !second.Truncated {
		t.Fatal("batch row limit not shared", err)
	}
	budget = resultBudget{rows: MaxRows, bytes: 20}
	_, err = collectBounded(&sampleRows{data: [][][]byte{{[]byte("first")}}}, &budget)
	if err != nil {
		t.Fatal(err)
	}
	second, err = collectBounded(&sampleRows{data: [][][]byte{{[]byte("second")}}}, &budget)
	if err != nil || len(second.Rows) != 0 || !second.Truncated {
		t.Fatal("batch byte limit not shared", err)
	}
}

func TestDatabaseDiagnosticsStayEphemeral(t *testing.T) {
	var result Result
	failure := &pgconn.PgError{
		Code: "23505", Message: "duplicate key value violates unique constraint",
		Detail: "Key (name)=(private-value) already exists.", Hint: "Choose another name.", Position: 7,
	}
	safeError(&result, failure)
	if result.ErrorMessage != failure.Message || result.ErrorDetail != failure.Detail || result.ErrorHint != failure.Hint || result.ErrorPosition != 7 {
		t.Fatal("native database diagnostics were lost")
	}
	result.ResultSets = []Result{result}
	result.CursorID, result.CursorExecutionID, result.CursorPage = 11, 12, 2
	result.CanFetchMore = true
	summary := resultSummary(result)
	if summary.ErrorMessage != "" || summary.ErrorDetail != "" || summary.ErrorHint != "" || len(summary.ResultSets) != 0 {
		t.Fatal("database details would persist in summary")
	}
	if result.ErrorDetail != failure.Detail || len(result.ResultSets) != 1 {
		t.Fatal("clearing summary changed the owner-visible cache")
	}
	if summary.CursorID != 0 || summary.CursorExecutionID != 0 || summary.CursorPage != 0 || summary.CanFetchMore || !result.CanFetchMore {
		t.Fatal("cursor authority would persist in a summary or clearing it changed the owner-visible result")
	}
	var transport Result
	safeError(&transport, errors.New("dial postgres://user:secret@private-host: refused"))
	if transport.ErrorMessage != "" {
		t.Fatal("connection error leaked credentials")
	}
	text := boundedDiagnostic(strings.Repeat("中", MaxCellBytes))
	if len(text) > MaxCellBytes || !utf8.ValidString(text) {
		t.Fatal("diagnostic exceeded UTF8 or size boundary")
	}
}
