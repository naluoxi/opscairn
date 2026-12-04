package dbworkspace

import (
	"encoding/json"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestGridSelectRequiresOrdinaryProjectionAndLiveLock(t *testing.T) {
	for _, engine := range []string{"postgres", "mysql", "mariadb", "oracle"} {
		for _, tc := range []struct {
			sql          string
			manual, want bool
		}{
			{"SELECT id, note FROM app.items", false, true},
			{"SELECT id, note FROM app.items FOR UPDATE", false, false},
			{"SELECT id, note FROM app.items FOR UPDATE", true, true},
			{"SELECT DISTINCT id FROM app.items", true, false},
			{"SELECT id FROM app.items GROUP BY id", true, false},
			{"UPDATE app.items SET note='x' WHERE id=1", true, false},
			{"SELECT id FROM app.items; SELECT note FROM app.items", true, false},
		} {
			if got := gridSelect(engine, tc.sql, tc.manual); got != tc.want {
				t.Errorf("%s manual=%t %s: %t", engine, tc.manual, tc.sql, got)
			}
		}
	}
}

func TestGridChangeTrustsServerRowsAndColumns(t *testing.T) {
	old, value := "entry", "replacement"
	p := GridPage{rows: [][]*string{{&old, &old}}, layout: gridLayout{columns: []gridColumn{{key: true}, {writable: true}}}}
	for _, changes := range [][]GridChange{
		nil, {{Row: 1, Cells: map[int]*string{1: &value}}}, {{Cells: map[int]*string{0: &value}}},
		{{Cells: map[int]*string{2: &value}}}, {{Cells: map[int]*string{1: &old}}},
		{{Cells: map[int]*string{1: nil}}, {Cells: map[int]*string{1: &value}}},
	} {
		if p.validate(changes) == nil {
			t.Fatal("accepted invalid row or field")
		}
	}
	if err := p.validate([]GridChange{{Cells: map[int]*string{1: nil}}}); err != nil {
		t.Fatal(err)
	}
}

func TestGridRequiresExplicitRowIndex(t *testing.T) {
	var c GridChange
	for _, input := range []string{`{"cells":{"1":null}}`, `{"row":null,"cells":{"1":"value"}}`} {
		if json.Unmarshal([]byte(input), &c) == nil {
			t.Fatalf("accepted missing row: %s", input)
		}
	}
	if err := json.Unmarshal([]byte(`{"row":0,"cells":{"1":null}}`), &c); err != nil || c.Row != 0 || len(c.Cells) != 1 {
		t.Fatal(err)
	}
}

func TestGridEngineRollbackNeedsRecognizedDatabaseError(t *testing.T) {
	for _, tc := range []struct {
		engine string
		code   uint16
		whole  bool
	}{
		{"mariadb", 1020, true}, {"mysql", 1020, false}, {"mysql", 1213, true}, {"mariadb", 1213, true}, {"mariadb", 1205, false}, {"postgres", 1213, false},
	} {
		e := gridWriteError(tc.engine, &mysql.MySQLError{Number: tc.code})
		if (e == errGridEngineRollback) != tc.whole {
			t.Errorf("%s %d: %v", tc.engine, tc.code, e)
		}
	}
}
