package dbworkspace

import (
	"encoding/json"
	"strings"

	"github.com/wasilibs/go-pgquery/parser"
)

// readOnlySQL controls the human confirmation UX, not database authorization.
// PostgreSQL's parser handles comments, CTEs and strings; native READ ONLY is an
// additional execution boundary. This does not sandbox privileged DB functions.
func readOnlySQL(statement string) bool {
	return len(readOnlyStatements(statement)) > 0
}

// Classify only the human confirmation prompt. A write never inherits the
// read-only execution path. Every root in a batch must qualify independently.
func postgresWritePrompt(statement string) (ordinary, unfiltered bool) {
	roots, err := aiSQLRoots(statement)
	if err != nil || len(roots) == 0 {
		return false, false
	}
	ordinary = true
	for _, root := range roots {
		for kind, value := range root {
			node, _ := value.(map[string]any)
			switch kind {
			case "SelectStmt", "VariableShowStmt":
				ordinary = ordinary && readOnlyNode(root, 0)
				continue
			case "UpdateStmt", "DeleteStmt":
				if node["whereClause"] == nil {
					unfiltered = true
					ordinary = false
				}
			case "InsertStmt":
				ordinary = ordinary && node["onConflictClause"] == nil
			default:
				ordinary = false
			}
			if ordinary {
				ordinary = node != nil && node["withClause"] == nil
				for _, child := range node {
					ordinary = ordinary && readOnlyNode(child, 0)
				}
			}
		}
	}
	return ordinary, unfiltered
}

// Split only AST-verified reads at PostgreSQL's byte offsets, never at literal
// semicolons (which may occur in quoted strings, identifiers or comments).
func readOnlyStatements(statement string) []string {
	return classifiedStatements(statement, true)
}

// Transaction-control scripts retain the existing extended-protocol rejection;
// they must not be split into commands that bypass the managed lifecycle.
func batchStatements(statement string) []string {
	return classifiedStatements(statement, false)
}

func classifiedStatements(statement string, readOnly bool) []string {
	encoded, err := parser.ParseToJSON(statement)
	if err != nil {
		return nil
	}
	var tree struct {
		Statements []struct {
			Statement map[string]any `json:"stmt"`
			Location  int            `json:"stmt_location"`
			Length    int            `json:"stmt_len"`
		} `json:"stmts"`
	}
	if json.Unmarshal([]byte(encoded), &tree) != nil || len(tree.Statements) == 0 {
		return nil
	}
	statements := make([]string, 0, len(tree.Statements))
	for _, item := range tree.Statements {
		root := item.Statement
		if (readOnly && ((root["SelectStmt"] == nil && root["VariableShowStmt"] == nil) || !readOnlyNode(root, 0))) || (!readOnly && root["TransactionStmt"] != nil) {
			return nil
		}
		end := len(statement)
		if item.Length > 0 {
			end = item.Location + item.Length
		}
		if item.Location < 0 || end > len(statement) || item.Location >= end {
			return nil
		}
		statements = append(statements, statement[item.Location:end])
	}
	return statements
}

func readOnlyNode(node any, depth int) bool {
	if depth > 128 {
		return false
	}
	switch value := node.(type) {
	case []any:
		for _, child := range value {
			if !readOnlyNode(child, depth+1) {
				return false
			}
		}
	case map[string]any:
		for key, child := range value {
			if strings.HasSuffix(key, "Stmt") && key != "SelectStmt" && key != "VariableShowStmt" {
				return false
			}
			if (key == "intoClause" || key == "lockingClause") && child != nil {
				return false
			}
			if key == "FuncCall" && !ordinaryFunction(child) {
				return false
			}
			if !readOnlyNode(child, depth+1) {
				return false
			}
		}
	}
	return true
}

func ordinaryFunction(node any) bool {
	object, ok := node.(map[string]any)
	if !ok {
		return false
	}
	names, ok := object["funcname"].([]any)
	if !ok || len(names) == 0 || len(names) > 2 {
		return false
	}
	parts := []string{}
	for _, name := range names {
		wrapper, ok := name.(map[string]any)
		if !ok {
			return false
		}
		value, ok := wrapper["String"].(map[string]any)
		if !ok {
			return false
		}
		part, ok := value["sval"].(string)
		if !ok {
			return false
		}
		parts = append(parts, part)
	}
	if len(parts) == 2 && parts[0] != "pg_catalog" {
		return false
	}
	switch parts[len(parts)-1] {
	case "count", "sum", "avg", "min", "max", "round", "abs", "ceil", "ceiling", "floor",
		"length", "char_length", "octet_length", "lower", "upper", "trim", "btrim", "ltrim", "rtrim",
		"substring", "substr", "replace", "concat", "concat_ws", "now", "current_date",
		"date_trunc", "date_part", "extract", "to_char", "json_agg", "jsonb_agg", "array_agg":
		return true
	}
	return false
}

// statementLabel names only an unambiguous, single relation. Complex queries
// deliberately fall back to the statement number in the UI.
func statementLabel(statement string) string {
	encoded, err := parser.ParseToJSON(statement)
	if err != nil {
		return ""
	}
	var tree struct {
		Statements []struct {
			Statement map[string]json.RawMessage `json:"stmt"`
		} `json:"stmts"`
	}
	if json.Unmarshal([]byte(encoded), &tree) != nil || len(tree.Statements) != 1 {
		return ""
	}
	for kind, value := range tree.Statements[0].Statement {
		var node struct {
			WithClause json.RawMessage `json:"withClause"`
			Operation  string          `json:"op"`
			From       []struct {
				Relation *struct {
					Name string `json:"relname"`
				} `json:"RangeVar"`
			} `json:"fromClause"`
			Relation *struct {
				Name string `json:"relname"`
			} `json:"relation"`
		}
		if json.Unmarshal(value, &node) != nil || len(node.WithClause) != 0 {
			return ""
		}
		switch kind {
		case "SelectStmt":
			var contents any
			if json.Unmarshal(value, &contents) != nil || containsNestedSelect(contents) {
				return ""
			}
			if (node.Operation == "" || node.Operation == "SETOP_NONE") && len(node.From) == 1 && node.From[0].Relation != nil {
				return node.From[0].Relation.Name
			}
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			if node.Relation != nil {
				return node.Relation.Name
			}
		}
	}
	return ""
}

func containsNestedSelect(node any) bool {
	switch value := node.(type) {
	case map[string]any:
		for key, child := range value {
			if key == "SelectStmt" || containsNestedSelect(child) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if containsNestedSelect(child) {
				return true
			}
		}
	}
	return false
}

func transactionControlSQL(statement string) bool {
	encoded, err := parser.ParseToJSON(statement)
	if err != nil {
		return false
	}
	var tree struct {
		Statements []struct {
			Statement map[string]json.RawMessage `json:"stmt"`
		} `json:"stmts"`
	}
	if json.Unmarshal([]byte(encoded), &tree) != nil {
		return false
	}
	for _, part := range tree.Statements {
		if part.Statement["TransactionStmt"] != nil {
			return true
		}
	}
	return false
}
