package dbworkspace

import (
	"strings"
	"unicode/utf8"

	mysqlparser "github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	parsermysql "github.com/pingcap/tidb/pkg/parser/mysql"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
)

func mysqlStatements(statement string) ([]ast.StmtNode, error) {
	if len(statement) > 64*1024 || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return nil, ErrInvalid
	}
	// Executable comments have different version gates in MySQL and MariaDB.
	// Until the parser models the selected server's gates, do not dispatch them.
	upper := strings.ToUpper(statement)
	if strings.Contains(upper, "/*!") || strings.Contains(upper, "/*M!") {
		return nil, ErrQueryCapability
	}
	p := mysqlparser.New()
	mode, _ := parsermysql.GetSQLMode("STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION")
	p.SetSQLMode(mode)
	parts, _, err := p.ParseSQL(statement)
	if err != nil || len(parts) == 0 || len(parts) > MaxReadStatements {
		return nil, ErrQueryCapability
	}
	return parts, nil
}

func mysqlControl(node ast.StmtNode) bool {
	switch node.(type) {
	case *ast.BeginStmt, *ast.CommitStmt, *ast.RollbackStmt, *ast.SavepointStmt,
		*ast.ReleaseSavepointStmt, *ast.SetStmt, *ast.UseStmt, *ast.SetRoleStmt,
		*ast.PrepareStmt, *ast.ExecuteStmt, *ast.DeallocateStmt, *ast.CallStmt:
		return true
	}
	return false
}

func mysqlReturnsRows(node ast.StmtNode) bool {
	switch node.(type) {
	case *ast.SelectStmt, *ast.SetOprStmt, *ast.ShowStmt, *ast.ExplainStmt:
		return true
	}
	return false
}

func mysqlWritePrompt(node ast.StmtNode) (ordinary, unfiltered bool) {
	switch n := node.(type) {
	case *ast.UpdateStmt:
		if n.Where == nil || n.With != nil || n.MultipleTable {
			return false, n.Where == nil
		}
	case *ast.DeleteStmt:
		if n.Where == nil || n.With != nil || n.IsMultiTable {
			return false, n.Where == nil
		}
	case *ast.InsertStmt:
		if n.IsReplace || len(n.OnDuplicate) != 0 || n.Select != nil {
			return false, false
		}
	default:
		return false, false
	}
	visitor := mysqlReadVisitor{safe: true, writeRoot: node}
	node.Accept(&visitor)
	return visitor.safe, false
}

func mysqlReadOnly(node ast.StmtNode, allowLockStatus bool) bool {
	if !mysqlReturnsRows(node) {
		return false
	}
	v := mysqlReadVisitor{safe: true, allowLockStatus: allowLockStatus}
	node.Accept(&v)
	return v.safe
}

// Admission is an AST walk over the entire statement, including subqueries.
// Unknown functions need confirmation; READ ONLY is an additional DB boundary,
// not a promise that privileged UDFs or stored code have no external effects.
type mysqlReadVisitor struct {
	safe            bool
	writeRoot       ast.StmtNode
	allowLockStatus bool
}

func (v *mysqlReadVisitor) Enter(node ast.Node) (ast.Node, bool) {
	if node == v.writeRoot {
		return node, false
	}
	switch n := node.(type) {
	case *ast.ExplainStmt:
		if n.Analyze {
			v.safe = false
		}
	case *ast.InsertStmt, *ast.UpdateStmt, *ast.DeleteStmt:
		v.safe = false
	case *ast.SelectStmt:
		if n.SelectIntoOpt != nil || n.LockInfo != nil {
			v.safe = false
		}
	case *ast.VariableExpr:
		if n.Value != nil {
			v.safe = false
		}
	case *ast.FuncCallExpr:
		if n.Schema.O != "" || !mysqlReadFunction(n.FnName.L, v.allowLockStatus) {
			v.safe = false
		}
	}
	return node, !v.safe
}

func (v *mysqlReadVisitor) Leave(node ast.Node) (ast.Node, bool) { return node, true }

func mysqlReadFunction(name string, allowLockStatus bool) bool {
	switch name {
	case "abs", "ceil", "ceiling", "floor", "round", "truncate", "mod", "pow", "power",
		"length", "char_length", "character_length", "octet_length", "lower", "upper",
		"concat", "concat_ws", "substring", "substr", "left", "right", "trim", "ltrim", "rtrim",
		"replace", "coalesce", "ifnull", "nullif", "if", "greatest", "least", "hex", "unhex",
		"now", "current_timestamp", "curdate", "curtime", "date", "year", "month", "day",
		"date_format", "datediff", "version", "database", "schema", "connection_id", "user", "current_user",
		"json_extract", "json_unquote", "json_length", "json_valid", "json_type":
		return true
	case "is_free_lock", "is_used_lock":
		return allowLockStatus
	}
	return false
}

func mysqlPlan(statement string) (SQLPlan, error) {
	parts, err := mysqlStatements(statement)
	if err != nil {
		return SQLPlan{}, err
	}
	plan := SQLPlan{}
	for index, part := range parts {
		step := SQLStep{SQL: part.OriginalText(), Kind: "sql"}
		if index+1 < len(parts) {
			// TiDB's intermediate OriginalText includes the real statement
			// delimiter. PostgreSQL's stmt_len excludes it. Tell the consumer
			// how to join these parser fragments; comments cannot decide this.
			step.JoinWithNext = "\n"
		}
		if mysqlControl(part) {
			plan.HasControls = true
			step.Kind = mysqlManagedControl(part)
			if step.Kind == "unsupported" {
				step.Message = "当前工作台尚不支持此事务或会话控制选项；后续语句未执行。"
			}
		}
		plan.Steps = append(plan.Steps, step)
	}
	return plan, nil
}

func mysqlManagedControl(node ast.StmtNode) string {
	if mysqlPlainBegin(node) {
		return "begin"
	}
	switch n := node.(type) {
	case *ast.CommitStmt:
		if n.CompletionType == ast.CompletionTypeDefault {
			return "commit"
		}
	case *ast.RollbackStmt:
		if n.CompletionType == ast.CompletionTypeDefault && n.SavepointName == "" {
			return "rollback"
		}
	}
	return "unsupported"
}

func mysqlEmptyEnd(parts []ast.StmtNode) string {
	if len(parts) == 1 && mysqlControl(parts[0]) {
		kind := mysqlManagedControl(parts[0])
		if kind == "commit" || kind == "rollback" {
			return kind
		}
	}
	return ""
}
