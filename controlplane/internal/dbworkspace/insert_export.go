package dbworkspace

import (
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

// Only direct projections from one relation may identify an INSERT target.
// Driver origins alone are insufficient: a join can project only its left side.
type InsertTarget struct {
	Schema  string         `json:"schema"`
	Table   string         `json:"table"`
	Columns []InsertColumn `json:"columns"`
}

type InsertColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

func jdbcInsertTarget(engine, statement string, columns []jdbcworker.Column) *InsertTarget {
	if len(columns) == 0 {
		return nil
	}
	var schema, table string
	var oracleColumns []string
	switch engine {
	case "postgres":
		schema, table = postgresInsertSource(statement)
	case "mysql", "mariadb":
		nodes, err := mysqlStatements(statement)
		if err != nil || len(nodes) != 1 {
			return nil
		}
		node, ok := nodes[0].(*ast.SelectStmt)
		if !ok || node.Fields == nil {
			return nil
		}
		source := mysqlLabelTable(node)
		if source == nil {
			return nil
		}
		schema, table = source.Schema.O, source.Name.O
		for _, field := range node.Fields.Fields {
			if _, direct := field.Expr.(*ast.ColumnNameExpr); !direct && field.WildCard == nil {
				return nil
			}
		}
	case "oracle":
		nodes, err := oracleStatements(statement)
		if err != nil || len(nodes) != 1 {
			return nil
		}
		source, ok := oracleCommentPlan(nodes[0])
		if !ok || !source.star && len(source.columns) != len(columns) {
			return nil
		}
		schema, table, oracleColumns = source.schema, source.table, source.columns
	default:
		return nil
	}
	if table == "" {
		return nil
	}
	target := &InsertTarget{Schema: schema, Table: table}
	seen := make(map[string]bool)
	for index, column := range columns {
		name := column.SourceColumn
		if engine == "oracle" {
			// Oracle's driver does not expose origins. The qualified grammar
			// above verifies the source and maps each direct projection.
			name = column.Name
			if len(oracleColumns) > 0 {
				name = oracleColumns[index]
			}
		} else {
			if target.Schema == "" {
				target.Schema = column.SourceSchema
			}
			if target.Schema == "" || column.SourceSchema != target.Schema || column.SourceTable != table {
				return nil
			}
		}
		if name == "" || seen[name] || column.Type == "" {
			return nil
		}
		seen[name] = true
		target.Columns = append(target.Columns, InsertColumn{Name: name, Type: column.Type})
	}
	return target
}

// RETURNING describes rows already produced by the write. This only maps its
// output columns; it never uses result-read or prepares another execution.
func postgresInsertSource(statement string) (string, string) {
	roots, err := aiSQLRoots(statement)
	if err != nil || len(roots) != 1 {
		return "", ""
	}
	var relation map[string]any
	var targets []any
	for kind, raw := range roots[0] {
		node, _ := raw.(map[string]any)
		if node["withClause"] != nil || node["intoClause"] != nil || node["usingClause"] != nil {
			return "", ""
		}
		switch kind {
		case "SelectStmt":
			from, _ := node["fromClause"].([]any)
			if len(from) != 1 || containsNestedSelect(node) {
				return "", ""
			}
			relation, _ = from[0].(map[string]any)["RangeVar"].(map[string]any)
			targets, _ = node["targetList"].([]any)
		case "InsertStmt", "UpdateStmt", "DeleteStmt":
			for key, child := range node {
				if key == "selectStmt" && kind == "InsertStmt" {
					// INSERT ... VALUES is represented as a SelectStmt in PostgreSQL.
					wrapper, _ := child.(map[string]any)
					values, _ := wrapper["SelectStmt"].(map[string]any)
					if values["valuesLists"] != nil && !containsNestedSelect(values) {
						continue
					}
				}
				if key == "fromClause" || containsNestedSelect(child) {
					return "", ""
				}
			}
			relation, _ = node["relation"].(map[string]any)
			targets, _ = node["returningList"].([]any)
		default:
			return "", ""
		}
	}
	if len(targets) == 0 {
		return "", ""
	}
	for _, field := range targets {
		target, _ := field.(map[string]any)["ResTarget"].(map[string]any)
		value, _ := target["val"].(map[string]any)
		if value["ColumnRef"] == nil {
			return "", ""
		}
	}
	schema, _ := relation["schemaname"].(string)
	table, _ := relation["relname"].(string)
	return schema, table
}

func attachInsertTarget(result *Result, engine, statement string, columns []jdbcworker.Column, budget *resultBudget) {
	if result.Truncated || len(result.Columns) == 0 || len(result.Columns) != len(columns) {
		return
	}
	target := jdbcInsertTarget(engine, statement, columns)
	if target == nil {
		return
	}
	encoded, _ := json.Marshal(target)
	if len(encoded) <= budget.bytes {
		budget.bytes -= len(encoded)
		result.InsertTarget = target
	}
}

// The legacy driver has SQL types and display labels but no origin names. Use
// only direct fields of the verified relation, or the unaliased star expansion.
func mysqlNativeOrigins(node *ast.SelectStmt, types []*sql.ColumnType) []jdbcworker.Column {
	source := mysqlLabelTable(node)
	if source == nil || node.Fields == nil || len(types) == 0 {
		return nil
	}
	fields := node.Fields.Fields
	star := len(fields) == 1 && fields[0].WildCard != nil
	if !star && len(fields) != len(types) {
		return nil
	}
	columns := make([]jdbcworker.Column, len(types))
	for i, t := range types {
		column := t.Name()
		if !star {
			ref, ok := fields[i].Expr.(*ast.ColumnNameExpr)
			if !ok || ref.Name == nil {
				return nil
			}
			column = ref.Name.Name.O
		}
		// Legacy results display raw binary bytes, not JDBC's base64 encoding.
		kind := strings.ToUpper(t.DatabaseTypeName())
		if strings.Contains(kind, "BLOB") || strings.Contains(kind, "BINARY") {
			return nil
		}
		columns[i] = jdbcworker.Column{Name: t.Name(), Type: kind, SourceSchema: source.Schema.O, SourceTable: source.Name.O, SourceColumn: column}
	}
	return columns
}
