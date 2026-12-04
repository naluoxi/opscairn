package dbworkspace

import (
	"reflect"
	"testing"
)

func TestOracleResultCommentsDoNotUseDisplayAliases(t *testing.T) {
	parts, err := oracleStatements(`SELECT t.id AS duplicate,t.note AS duplicate,t.id+1 AS id,'constant' AS note FROM APP.ITEMS t`)
	if err != nil {
		t.Fatal(err)
	}
	source, ok := oracleCommentPlan(parts[0])
	if !ok || source.schema != "APP" || source.table != "ITEMS" {
		t.Fatal("explicit table and alias were not recognized", source)
	}
	comments := oracleResultComments(source, []string{"DUPLICATE", "DUPLICATE", "ID", "NOTE"}, map[string]string{"ID": "编号", "NOTE": "备注"})
	if !reflect.DeepEqual(comments, []string{"编号", "备注", "", ""}) {
		t.Fatal("display aliases or expressions replaced the direct source", comments)
	}
	if oracleResultComments(source, []string{"ID"}, map[string]string{"ID": "编号"}) != nil {
		t.Fatal("unexpected result width received positional comments")
	}
}

func TestOracleResultCommentQuotedIdentifiersAndStars(t *testing.T) {
	parts, err := oracleStatements(`SELECT t."Case ID" AS "display" FROM "Mixed Schema"."Quoted Name" t`)
	if err != nil {
		t.Fatal(err)
	}
	source, ok := oracleCommentPlan(parts[0])
	if !ok || source.schema != "Mixed Schema" || source.table != "Quoted Name" || !reflect.DeepEqual(source.columns, []string{"Case ID"}) {
		t.Fatal("quoted source identity lost its case or spacing", source)
	}
	for _, sql := range []string{`SELECT * FROM APP.ITEMS`, `SELECT t.* FROM APP.ITEMS t`, `SELECT APP.ITEMS.* FROM APP.ITEMS`} {
		parts, err = oracleStatements(sql)
		if err != nil {
			t.Fatal(err)
		}
		source, ok = oracleCommentPlan(parts[0])
		if !ok || !source.star {
			t.Fatal("simple wildcard source unavailable", sql, source)
		}
		comments := oracleResultComments(source, []string{"ID", "Case ID"}, map[string]string{"ID": "编号", "Case ID": "引用字段"})
		if !reflect.DeepEqual(comments, []string{"编号", "引用字段"}) {
			t.Fatal("native wildcard column names were folded or reordered", comments)
		}
	}
}

func TestOracleResultCommentsLeaveUnprovenSourcesEmpty(t *testing.T) {
	for _, sql := range []string{
		`SELECT id FROM items`,
		`SELECT a.id,b.id FROM APP.A a JOIN APP.B b ON a.id=b.id`,
		`SELECT id FROM APP.ITEMS UNION ALL SELECT id FROM APP.OTHER`,
		`WITH x AS (SELECT id FROM APP.ITEMS) SELECT id FROM x`,
		`SELECT (SELECT id FROM APP.OTHER WHERE rownum=1) FROM APP.ITEMS`,
		`SELECT t.*,id+1 FROM APP.ITEMS t`,
		`SELECT id FROM APP.ITEMS@OTHER_DB`,
		`SELECT id FROM APP.ITEMS AS OF SCN 123`,
		`SELECT abs(id) AS id FROM APP.ITEMS`,
		`SELECT note.field AS id FROM APP.ITEMS`,
	} {
		parts, err := oracleStatements(sql)
		if err != nil {
			t.Fatal("boundary fixture must parse before comment eligibility", sql, err)
		}
		if source, ok := oracleCommentPlan(parts[0]); ok {
			t.Fatal("unproven source acquired a comment plan", sql, source)
		}
	}
}
