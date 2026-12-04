package dbworkspace

import (
	"encoding/json"

	"github.com/wasilibs/go-pgquery/parser"
)

// ClassifyExecutionSQL classifies actual PostgreSQL syntax, not a leading
// keyword. "write" does not prove that triggers have no effects.
func ClassifyExecutionSQL(statement string) (risk, code string) {
	return ClassifyExecutionSQLInTransaction(statement, false)
}

// ClassifyExecutionSQLInTransaction accounts for the original connection's
// explicit READ WRITE transaction. A syntactic read there lacks the automatic
// READ ONLY boundary and may execute writes through views, operators or casts.
func ClassifyExecutionSQLInTransaction(statement string, readWriteTransaction bool) (risk, code string) {
	if readOnlySQL(statement) {
		if readWriteTransaction {
			return "unknown", "sql_transaction_read_unprotected"
		}
		return "read", ""
	}
	encoded, err := parser.ParseToJSON(statement)
	if err != nil {
		return "unknown", "sql_parse_error"
	}
	var tree struct {
		Statements []struct {
			Statement map[string]any `json:"stmt"`
		} `json:"stmts"`
	}
	if json.Unmarshal([]byte(encoded), &tree) != nil || len(tree.Statements) == 0 {
		return "unknown", "sql_unclassified"
	}
	for _, entry := range tree.Statements {
		if len(entry.Statement) != 1 {
			return "unknown", "sql_unclassified"
		}
		for kind, raw := range entry.Statement {
			body, ok := raw.(map[string]any)
			if !ok {
				return "unknown", "sql_unclassified"
			}
			switch kind {
			case "SelectStmt", "VariableShowStmt":
				if !readOnlyNode(entry.Statement, 0) {
					return "unknown", "sql_side_effect_unknown"
				}
				if readWriteTransaction {
					return "unknown", "sql_transaction_read_unprotected"
				}
			case "InsertStmt":
				if !executionInsertExpressions(body) {
					return "unknown", "sql_side_effect_unknown"
				}
			case "UpdateStmt", "DeleteStmt":
				truth, known := executionPredicateTruth(body["whereClause"], 0)
				if body["whereClause"] == nil || (known && truth) {
					if kind == "UpdateStmt" {
						return "dangerous", "sql_unconditional_update"
					}
					return "dangerous", "sql_unconditional_delete"
				}
				if !readOnlyNode(body, 0) {
					return "unknown", "sql_side_effect_unknown"
				}
				if !executionPredicateSupported(body["whereClause"], 0) {
					return "unknown", "sql_predicate_unresolved"
				}
			case "CreateStmt", "AlterTableStmt", "DropStmt", "TruncateStmt", "IndexStmt":
				return "dangerous", "sql_schema_change"
			default:
				return "dangerous", "sql_statement_restricted"
			}
		}
	}
	return "write", "sql_write"
}

func executionInsertExpressions(body map[string]any) bool {
	other := make(map[string]any, len(body))
	for key, child := range body {
		if key == "selectStmt" {
			wrapper, ok := child.(map[string]any)
			if !ok {
				return false
			}
			query, ok := wrapper["SelectStmt"].(map[string]any)
			if !ok || query["valuesLists"] == nil || containsNestedSelect(query) || !readOnlyNode(child, 0) {
				return false
			}
			continue
		}
		other[key] = child
	}
	return readOnlyNode(other, 0)
}
