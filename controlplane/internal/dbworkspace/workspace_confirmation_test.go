package dbworkspace

import "testing"

func TestWorkspaceOrdinaryDML(t *testing.T) {
	cases := []struct {
		sql      string
		ordinary bool
	}{
		{"INSERT INTO x (id) VALUES (7)", true},
		{"UPDATE x SET v='new' WHERE id=7", true},
		{"DELETE FROM x WHERE id IN (SELECT id FROM y WHERE id=7)", true},
		{"UPDATE x SET v='WHERE id=7' /* WHERE id=7 */", false},
		{"UPDATE x SET v=(SELECT v FROM y WHERE id=7)", false},
		{"DELETE FROM x -- WHERE id=7\n", false},
		{"UPDATE x SET v='a; WHERE id=1' WHERE id=2; DELETE FROM x WHERE id=3", true},
		{"UPDATE x SET v='a' WHERE id=1; DELETE FROM x", false},
		{"TRUNCATE TABLE x", false},
		{"DROP TABLE x", false},
	}
	for _, tc := range cases {
		if got, _ := postgresWritePrompt(tc.sql); got != tc.ordinary {
			t.Errorf("PostgreSQL %s: got %v", tc.sql, got)
		}
		mysql, err := mysqlStatements(tc.sql)
		if err != nil {
			t.Fatal(tc.sql, err)
		}
		got := true
		for _, stmt := range mysql {
			ordinary, _ := mysqlWritePrompt(stmt)
			got = got && ordinary
		}
		if got != tc.ordinary {
			t.Errorf("MySQL %s: got %v", tc.sql, got)
		}
		oracle, err := oracleStatements(tc.sql)
		if err != nil {
			t.Fatal(tc.sql, err)
		}
		got = true
		for _, stmt := range oracle {
			got = got && !stmt.Denied && stmt.ordinaryDML
		}
		if got != tc.ordinary {
			t.Errorf("Oracle %s: got %v", tc.sql, got)
		}
	}
	for _, q := range []string{"DELETE FROM x /* WHERE */", "UPDATE x SET v=(SELECT v FROM y WHERE id=7)", "DROP TABLE y; DELETE FROM x"} {
		if _, missing := postgresWritePrompt(q); !missing {
			t.Errorf("missing unfiltered write notice for %s", q)
		}
	}
	for _, statement := range []string{
		"WITH gone AS (DELETE FROM x RETURNING *) UPDATE y SET v=1 WHERE id=2",
		"WITH gone AS (DELETE FROM x RETURNING *) SELECT * FROM gone",
		"UPDATE x SET v=side_effect() WHERE id=7", "UPDATE x SET",
	} {
		if ordinary, _ := postgresWritePrompt(statement); ordinary {
			t.Errorf("unexpected confirmation exemption for %s", statement)
		}
	}
}
