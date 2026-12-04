package dbworkspace

import "testing"

func TestStatementLabelOnlyNamesUnambiguousTables(t *testing.T) {
	for statement, expected := range map[string]string{
		`SELECT * FROM public.campus`:                              "campus",
		`SELECT c.id FROM "Course" c WHERE c.id=1`:                 "Course",
		`UPDATE public.campus SET name='new' RETURNING id`:         "campus",
		`INSERT INTO campus(id) VALUES(1) RETURNING id`:            "campus",
		`DELETE FROM campus WHERE id=1`:                            "campus",
		`SELECT * FROM campus c JOIN course d ON c.id=d.campus_id`: "",
		`SELECT * FROM campus, course`:                             "",
		`SELECT * FROM campus UNION SELECT * FROM course`:          "",
		`WITH c AS (SELECT * FROM campus) SELECT * FROM c`:         "",
		`SELECT (SELECT count(*) FROM course) FROM campus`:         "",
		`SELECT * FROM (SELECT * FROM campus) c`:                   "",
		`SELECT 1`:                                                 "",
		`SELECT ';' FROM campus; SELECT * FROM course`:             "",
		`not valid SQL`: "",
	} {
		if label := statementLabel(statement); label != expected {
			t.Errorf("label for %q = %q, want %q", statement, label, expected)
		}
	}
	result := Result{StatementLabel: "private_table", StatementSQL: "SELECT secret FROM private_table"}
	summary := resultSummary(result)
	if summary.StatementLabel != "" || summary.StatementSQL != "" || result.StatementSQL == "" {
		t.Fatal("statement context must stay ephemeral without mutating the owner-visible result")
	}
}

func TestUpdatedRowsExcludeSelectAndSurviveSummary(t *testing.T) {
	result := Result{ResultSets: []Result{
		{CommandTag: "SELECT 500", Affected: 500},
		{CommandTag: "UPDATE 3", Affected: 3, Rows: [][]*string{{nil}}},
		{CommandTag: "INSERT 0 2", Affected: 2},
		{CommandTag: "DELETE 0", Affected: 0},
	}}
	result.UpdatedRows = reportedUpdatedRows(result)
	if result.UpdatedRows != "5" || resultSummary(result).UpdatedRows != "5" {
		t.Fatal("SELECT or truncated RETURNING rows changed the DML total")
	}
}
