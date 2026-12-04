package dbworkspace

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type samplePostgresReader struct {
	fields []pgconn.FieldDescription
	data   [][][]byte
	offset int
	tag    string
	err    error
	closes int
}

func (r *samplePostgresReader) FieldDescriptions() []pgconn.FieldDescription { return r.fields }
func (r *samplePostgresReader) NextRow() bool {
	r.offset++
	return r.offset <= len(r.data)
}
func (r *samplePostgresReader) Values() [][]byte { return r.data[r.offset-1] }
func (r *samplePostgresReader) Close() (pgconn.CommandTag, error) {
	r.closes++
	return pgconn.NewCommandTag(r.tag), r.err
}

func TestPostgresResultCommandAndGrid(t *testing.T) {
	for _, tag := range []string{"UPDATE 0", "INSERT 0 3", "CREATE TABLE"} {
		reader := &samplePostgresReader{tag: tag}
		rows := &postgresResultRows{reader: reader}
		result, err := collect(rows)
		if err != nil || len(result.Columns) != 0 || len(result.Rows) != 0 || rows.tag.String() != tag || reader.closes != 1 {
			t.Fatalf("command-only result lost: %s", tag)
		}
	}
	// Display limits must not turn a RETURNING command's affected count into
	// the number of retained rows, and NULL must remain distinct from empty text.
	reader := &samplePostgresReader{
		fields: []pgconn.FieldDescription{{Name: "value"}},
		data:   [][][]byte{{nil}, {[]byte("")}, {[]byte("third")}},
		tag:    "UPDATE 3",
	}
	rows := &postgresResultRows{reader: reader}
	result, err := collectBounded(rows, &resultBudget{rows: 2, bytes: MaxBytes})
	if err != nil || !result.Truncated || len(result.Rows) != 2 || rows.tag.RowsAffected() != 3 {
		t.Fatal("truncation changed command count", err)
	}
	if result.Rows[0][0] != nil || result.Rows[1][0] == nil || *result.Rows[1][0] != "" || reader.closes != 1 {
		t.Fatal("NULL, empty text or protocol close changed")
	}
	failure := errors.New("response lost after execution")
	rows = &postgresResultRows{reader: &samplePostgresReader{err: failure}}
	if _, err := collect(rows); !errors.Is(err, failure) {
		t.Fatal("completion failure was hidden")
	}
}
