package dbworkspace

import (
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

func TestSingleSourceInsertTarget(t *testing.T) {
	for _, engine := range []string{"postgres", "mysql", "mariadb", "oracle"} {
		t.Run(engine, func(t *testing.T) {
			c := jdbcworker.Column{Name: "DISPLAY", SourceSchema: "APP", SourceTable: "X", SourceColumn: "ID", Type: "INTEGER"}
			if engine == "oracle" {
				c.SourceSchema, c.SourceTable, c.SourceColumn = "", "", ""
			}
			source := "APP.X"
			if engine == "postgres" {
				source = `"APP"."X"`
			}
			target := jdbcInsertTarget(engine, "SELECT ID AS DISPLAY FROM "+source, []jdbcworker.Column{c})
			if target == nil || target.Schema != "APP" || target.Table != "X" || target.Columns[0].Name != "ID" {
				t.Fatalf("alias lost its source: %+v", target)
			}
			for _, sql := range []string{
				"SELECT a.ID FROM " + source + " a JOIN " + source + " b ON a.ID=b.ID",
				"SELECT a.ID FROM " + source + " a, " + source + " b",
				"SELECT ID+1 FROM " + source,
				"SELECT ID FROM " + source + " UNION ALL SELECT ID FROM " + source,
				"SELECT ID FROM " + source + " WHERE ID IN (SELECT ID FROM " + source + ")",
				"WITH v AS (SELECT ID FROM " + source + ") SELECT ID FROM v",
				"SELECT ID, ID FROM " + source,
			} {
				cols := []jdbcworker.Column{c}
				if sql == "SELECT ID, ID FROM "+source {
					cols = append(cols, c)
				}
				if target := jdbcInsertTarget(engine, sql, cols); target != nil {
					t.Errorf("unexpected INSERT source for %s: %+v", sql, target)
				}
			}
			if engine != "oracle" {
				c.SourceColumn = ""
				if jdbcInsertTarget(engine, "SELECT * FROM "+source, []jdbcworker.Column{c}) != nil {
					t.Fatal("accepted incomplete driver metadata")
				}
			}
		})
	}
}

func TestPostgresReturningInsertTarget(t *testing.T) {
	col := jdbcworker.Column{Name: "alias", SourceSchema: "public", SourceTable: "items", SourceColumn: "id", Type: "int4"}
	for _, tc := range []struct {
		sql  string
		want bool
	}{
		{"UPDATE items SET id=id WHERE id=2 RETURNING id AS alias", true},
		{"INSERT INTO items (id) VALUES (2) RETURNING id", true},
		{"DELETE FROM items WHERE id=2 RETURNING *", true},
		{"UPDATE items SET id=b.id FROM items b WHERE items.id=b.id RETURNING items.id", false},
		{"INSERT INTO items SELECT id FROM other RETURNING id", false},
		{"DELETE FROM items USING other WHERE items.id=other.id RETURNING items.id", false},
		{"UPDATE items SET id=id WHERE id=2 RETURNING id+1", false},
	} {
		if got := jdbcInsertTarget("postgres", tc.sql, []jdbcworker.Column{col}) != nil; got != tc.want {
			t.Errorf("%s: got %v", tc.sql, got)
		}
	}
}
