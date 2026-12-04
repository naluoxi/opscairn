package dbworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/sqlcell"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

type mysqlCommentKey struct{ schema, table, column string }
type mysqlCommentSources struct {
	tables      []mysqlQueryTable
	unsupported bool
}

func (v *mysqlCommentSources) Enter(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.WithClause:
		v.unsupported = true
	case *ast.TableName:
		v.tables = append(v.tables, mysqlQueryTable{schema: n.Schema.O, name: n.Name.O})
	}
	return node, false
}

func (v *mysqlCommentSources) Leave(node ast.Node) (ast.Node, bool) { return node, true }

// Fetch bounded descriptors on the original connection before a streaming
// SELECT. MySQL SHOW CREATE and MariaDB SHOW FULL COLUMNS resolve temporary
// tables too, without the MySQL INFORMATION_SCHEMA snapshot side effect.
// These source candidates never determine which output column gets a comment:
// that binding also requires the driver's actual source metadata below.
func mysqlJDBCComments(ctx context.Context, session *jdbcworker.Session, engine, database string, node ast.StmtNode) (map[mysqlCommentKey]string, error) {
	if ctx.Err() != nil {
		return nil, &jdbcworker.Failure{Result: jdbcworker.Result{Code: "jdbc_cancelled_not_dispatched", Known: true}}
	}
	if _, ok := node.(*ast.SelectStmt); !ok {
		return nil, nil
	}
	var sources mysqlCommentSources
	node.Accept(&sources)
	if sources.unsupported || len(sources.tables) > 8 {
		return nil, nil
	}
	comments := map[mysqlCommentKey]string{}
	seen := map[mysqlQueryTable]bool{}
	for _, table := range sources.tables {
		if table.schema == "" {
			table.schema = database
		}
		if table.schema == "" || table.name == "" || seen[table] {
			continue
		}
		seen[table] = true
		query, rows := "SHOW CREATE TABLE ", 1
		if engine == "mariadb" {
			// MariaDB's native collations need not be in the MySQL parser.
			// Its original-connection catalog observations preserve RR views.
			query, rows = "SHOW FULL COLUMNS FROM ", MaxRows
		}
		native, err := session.Execute(ctx, query+mysqlQuoteIdentifier(table.schema)+"."+mysqlQuoteIdentifier(table.name), nil,
			jdbcworker.Limits{Rows: rows, CellBytes: MaxCellBytes, ResultBytes: 128 * 1024})
		if err != nil {
			var failure *jdbcworker.Failure
			if errors.As(err, &failure) && mysqlCommentUnavailable(failure.Result) {
				continue // Optional metadata cannot replace the user's SQL error.
			}
			return nil, err // Cancellation/lost transport must not dispatch SQL.
		}
		if engine == "mariadb" {
			nameIndex, commentIndex := -1, -1
			for index, column := range native.Columns {
				if strings.EqualFold(column.Name, "Field") {
					nameIndex = index
				}
				if strings.EqualFold(column.Name, "Comment") {
					commentIndex = index
				}
			}
			if native.MoreRows || nameIndex < 0 || commentIndex < 0 {
				continue
			}
			for _, row := range native.Rows {
				if len(row) != len(native.Columns) {
					continue
				}
				name, comment := row[nameIndex], row[commentIndex]
				if name.Kind == jdbcworker.Text && comment.Kind == jdbcworker.Text && !name.Truncated && !comment.Truncated && !name.ReadError && !comment.ReadError {
					comments[mysqlCommentKey{table.schema, table.name, string(name.Data)}] = string(comment.Data)
				}
			}
			continue
		}
		if native.MoreRows || len(native.Columns) != 2 || len(native.Rows) != 1 || len(native.Rows[0]) != 2 {
			continue // Views or an incomplete descriptor have no proven mapping.
		}
		cell := native.Rows[0][1]
		if cell.Kind != jdbcworker.Text || cell.ReadError || cell.Truncated {
			continue
		}
		for column, comment := range mysqlDefinitionComments(string(cell.Data), table.name) {
			comments[mysqlCommentKey{table.schema, table.name, column}] = comment
		}
	}
	return comments, nil
}

func mysqlCommentUnavailable(result jdbcworker.Result) bool {
	if !result.Known || result.Code != "jdbc_sql_error" {
		return false
	}
	// Only missing objects or descriptor privileges are optional. In particular,
	// deadlocks and lock timeouts may have ended the original native transaction.
	switch result.VendorCode {
	case 1044, 1049, 1142, 1143, 1146:
		return true
	}
	return false
}

func mysqlDefinitionComments(definition, table string) map[string]string {
	parts, err := mysqlStatements(definition)
	if err != nil || len(parts) != 1 {
		return nil
	}
	create, ok := parts[0].(*ast.CreateTableStmt)
	if !ok || create.Table == nil || create.Table.Name.O != table || create.Select != nil || create.ReferTable != nil {
		return nil
	}
	comments := map[string]string{}
	for _, column := range create.Cols {
		for _, option := range column.Options {
			if option.Tp == ast.ColumnOptionComment {
				if value, ok := option.Expr.(ast.ValueExpr); ok {
					comments[column.Name.Name.O] = value.GetString()
				}
			}
		}
	}
	return comments
}

func mysqlResultComments(node ast.StmtNode, columns []jdbcworker.Column, source map[mysqlCommentKey]string) []string {
	selectNode, ok := node.(*ast.SelectStmt)
	if !ok || selectNode.Fields == nil || len(source) == 0 {
		return nil
	}
	star, expression := false, false
	for _, field := range selectNode.Fields.Fields {
		_, direct := field.Expr.(*ast.ColumnNameExpr)
		star = star || field.WildCard != nil
		expression = expression || field.WildCard == nil && !direct
	}
	if star && expression || !star && len(selectNode.Fields.Fields) != len(columns) {
		return nil // Do not guess where an expanded star places an expression.
	}
	comments := make([]string, len(columns))
	for index, column := range columns {
		if !star {
			if _, direct := selectNode.Fields.Fields[index].Expr.(*ast.ColumnNameExpr); !direct {
				continue
			}
		}
		if column.SourceSchema != "" && column.SourceTable != "" && column.SourceColumn != "" {
			comments[index] = source[mysqlCommentKey{column.SourceSchema, column.SourceTable, column.SourceColumn}]
		}
	}
	return comments
}

func attachResultColumnComments(result *Result, comments []string, budget *resultBudget) {
	if len(comments) == 0 || len(comments) != len(result.Columns) {
		return
	}
	values := make([]string, len(comments))
	for index, comment := range comments {
		values[index], _ = sqlcell.Text(comment, MaxCellBytes)
	}
	encoded, _ := json.Marshal(values)
	if len(encoded) <= budget.bytes {
		budget.bytes -= len(encoded)
		result.ColumnComments = values
	}
}

func mysqlJDBCWindow(ctx context.Context, session *jdbcworker.Session, engine, database string, node ast.StmtNode, offset idgen.Long, limit int, budget *resultBudget) (Result, jdbcworker.Result, error) {
	comments, err := mysqlJDBCComments(ctx, session, engine, database, node)
	if err != nil {
		var failure *jdbcworker.Failure
		if errors.As(err, &failure) && failure.Result.Known && !failure.Result.Dispatched {
			return Result{}, failure.Result, err
		}
		return Result{}, jdbcworker.Result{Code: "jdbc_not_dispatched"}, err
	}
	result, native, err := jdbcResultWindow(ctx, session, engine, node.OriginalText(), offset, limit, budget)
	if err == nil {
		attachResultColumnComments(&result, mysqlResultComments(node, native.Columns, comments), budget)
	}
	return result, native, err
}
