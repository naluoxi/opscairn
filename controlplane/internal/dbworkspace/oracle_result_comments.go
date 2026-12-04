package dbworkspace

import (
	"context"
	"errors"
	"strings"

	"github.com/antlr4-go/antlr/v4"
	"github.com/bytebase/parser/plsql"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

type oracleCommentSource struct {
	schema, table, alias string
	columns              []string
	star                 bool
}

// Oracle's standard result metadata has no original table/schema identity.
// Reuse the existing grammar for a simple, explicitly qualified source only;
// do not infer a default schema, expand synonyms or parse SQL with string splits.
func oracleCommentPlan(statement oracleStatement) (oracleCommentSource, bool) {
	var source oracleCommentSource
	if !statement.Query || statement.Denied || statement.node == nil {
		return source, false
	}
	var from *plsql.From_clauseContext
	var selected *plsql.Selected_listContext
	blocks, fromCount, selectedCount := 0, 0, 0
	walkOracle(statement.node, func(node antlr.Tree) {
		switch value := node.(type) {
		case *plsql.Query_blockContext:
			blocks++
		case *plsql.From_clauseContext:
			from, fromCount = value, fromCount+1
		case *plsql.Selected_listContext:
			selected, selectedCount = value, selectedCount+1
		}
	})
	if blocks != 1 || fromCount != 1 || selectedCount != 1 {
		return source, false
	}
	var table *plsql.Tableview_nameContext
	aliasText := ""
	tables, aliases := 0, 0
	walkOracle(from, func(node antlr.Tree) {
		switch value := node.(type) {
		case *plsql.Tableview_nameContext:
			table, tables = value, tables+1
		case *plsql.Table_aliasContext:
			aliasText, aliases = value.GetText(), aliases+1
		}
	})
	if tables != 1 || aliases > 1 || table.Identifier() == nil || table.Id_expression() == nil ||
		table.AT_SIGN() != nil || table.Partition_extension_clause() != nil || table.Xmltable() != nil ||
		!strings.EqualFold(from.GetText(), "FROM"+table.GetText()+aliasText) {
		return source, false
	}
	source.schema, source.table = oracleIdentifier(table.Identifier().GetText()), oracleIdentifier(table.Id_expression().GetText())
	source.alias = source.table
	if aliasText != "" {
		source.alias = oracleIdentifier(aliasText)
	}
	if selected.ASTERISK() != nil {
		source.star = true
		return source, true
	}
	fields := selected.AllSelect_list_elements()
	if len(fields) == 1 && fields[0].Table_wild() != nil {
		name := fields[0].Table_wild().Tableview_name()
		if name.Identifier() != nil && (name.Id_expression() == nil && oracleIdentifier(name.Identifier().GetText()) == source.alias ||
			name.Id_expression() != nil && aliasText == "" && oracleIdentifier(name.Identifier().GetText()) == source.schema && oracleIdentifier(name.Id_expression().GetText()) == source.table) {
			source.star = true
			return source, true
		}
		return source, false
	}
	direct := false
	for _, field := range fields {
		if field.Table_wild() != nil || field.Expression() == nil {
			return source, false // Mixed star expansion has no proven positions.
		}
		column := ""
		walkOracle(field.Expression(), func(node antlr.Tree) {
			value, ok := node.(*plsql.General_elementContext)
			if !ok || value.GetText() != field.Expression().GetText() {
				return
			}
			var names []string
			for _, part := range value.AllGeneral_element_part() {
				if part.Id_expression() == nil || part.GetText() != part.Id_expression().GetText() {
					return // Calls, links and character-set introducers are not columns.
				}
				names = append(names, oracleIdentifier(part.Id_expression().GetText()))
			}
			if len(names) == 1 || len(names) == 2 && names[0] == source.alias ||
				len(names) == 3 && aliasText == "" && names[0] == source.schema && names[1] == source.table {
				column = names[len(names)-1]
			}
		})
		direct = direct || column != ""
		source.columns = append(source.columns, column)
	}
	return source, direct
}

func oracleResultComments(source oracleCommentSource, columns []string, catalog map[string]string) []string {
	if !source.star && len(source.columns) != len(columns) {
		return nil
	}
	comments := make([]string, len(columns))
	for index, name := range columns {
		if !source.star {
			name = source.columns[index]
		}
		comments[index] = catalog[name]
	}
	return comments
}

// Run only after the user's first read, on its original connection. This avoids
// establishing an earlier SERIALIZABLE/READ ONLY snapshot just for annotations.
// Fetch pages reuse these bounded strings without catalog SQL or extra row reads.
func addOracleColumnComments(ctx context.Context, session *jdbcworker.Session, statement oracleStatement, result *Result, budget *resultBudget) error {
	source, ok := oracleCommentPlan(statement)
	if !ok || len(result.Columns) == 0 {
		return nil
	}
	query := `SELECT c.COLUMN_NAME,m.COMMENTS FROM SYS.ALL_TAB_COLUMNS c
        JOIN SYS.ALL_OBJECTS o ON o.OWNER=c.OWNER AND o.OBJECT_NAME=c.TABLE_NAME AND o.OBJECT_TYPE IN ('TABLE','VIEW')
        LEFT JOIN SYS.ALL_COL_COMMENTS m ON m.OWNER=c.OWNER AND m.TABLE_NAME=c.TABLE_NAME AND m.COLUMN_NAME=c.COLUMN_NAME
        WHERE c.OWNER=:1 AND c.TABLE_NAME=:2 ORDER BY c.COLUMN_ID`
	native, err := session.Execute(ctx, query, []jdbcworker.Parameter{
		{Kind: jdbcworker.Text, Data: []byte(source.schema)}, {Kind: jdbcworker.Text, Data: []byte(source.table)},
	}, jdbcworker.Limits{Rows: MaxRows, CellBytes: MaxCellBytes, ResultBytes: 128 * 1024})
	if err != nil {
		var failure *jdbcworker.Failure
		if ctx.Err() == nil && errors.As(err, &failure) && failure.Result.Known && failure.Result.Code == "jdbc_sql_error" {
			return nil // The user query already completed; optional catalog SQL failed.
		}
		return err
	}
	if native.MoreRows || len(native.Columns) != 2 {
		return nil
	}
	catalog := map[string]string{}
	for _, row := range native.Rows {
		if len(row) != 2 || row[0].Kind != jdbcworker.Text || row[0].Truncated || row[0].ReadError || row[1].Truncated || row[1].ReadError {
			return nil
		}
		if row[1].Kind == jdbcworker.Text {
			catalog[string(row[0].Data)] = string(row[1].Data)
		}
	}
	if len(catalog) == 0 {
		return nil
	}
	attachResultColumnComments(result, oracleResultComments(source, result.Columns, catalog), budget)
	return nil
}
