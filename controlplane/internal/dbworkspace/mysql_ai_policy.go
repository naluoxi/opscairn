package dbworkspace

import (
	"regexp"
	"strings"

	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"
)

// MySQLCredentialReviewSQL renders identifiers and literals unambiguously for
// the shared credential inspector. Only the original SQL is ever dispatched.
func MySQLCredentialReviewSQL(statement string) (string, []string, bool) {
	parts, err := mysqlStatements(statement)
	if err != nil {
		return "", nil, false
	}
	var text strings.Builder
	for i, part := range parts {
		if i != 0 {
			text.WriteString(";\n")
		}
		flags := format.RestoreStringSingleQuotes | format.RestoreNameDoubleQuotes | format.RestoreStringWithoutDefaultCharset
		if err := part.Restore(format.NewRestoreCtx(flags, &text)); err != nil {
			return "", nil, false
		}
	}
	// Restore drops comments. Keep their contents in the review, ignoring
	// comment markers inside MySQL strings and quoted identifiers.
	var comments []string
	for _, token := range mysqlReviewTokens.FindAllString(statement, -1) {
		switch {
		case strings.HasPrefix(token, "#"):
			comments = append(comments, token[1:])
		case strings.HasPrefix(token, "--"):
			comments = append(comments, token[2:])
		case strings.HasPrefix(token, "/*"):
			comments = append(comments, strings.TrimSuffix(token[2:], "*/"))
		}
	}
	return text.String(), comments, true
}

var mysqlReviewTokens = regexp.MustCompile("(?s)`(?:``|[^`])*`" + `|'(?:\\.|''|[^'\\])*'|"(?:\\.|""|[^"\\])*"|#[^\r\n]*|--(?:[\x00-\x09\x0b\x0c\x0e-\x20][^\r\n]*|[\r\n]|$)|/\*.*?(?:\*/|$)`)

// The first MySQL execution capability retains the manual SQL grammar and
// managed lifecycle. It does not reuse PostgreSQL's parser or catalog evidence.
func mysqlAIAdmission(statement string, full bool) string {
	parts, err := mysqlStatements(statement)
	if err != nil {
		return "sql_capability_unavailable"
	}
	for _, part := range parts {
		if mysqlControl(part) {
			return "sql_transaction_tool_required"
		}
		if full {
			continue
		}
		secret := mysqlAISecrets{}
		part.Accept(&secret)
		if secret.found {
			return "sql_secret_channel_required"
		}
		switch part.(type) {
		case *ast.CreateDatabaseStmt, *ast.DropDatabaseStmt, *ast.DropUserStmt:
			return "sql_resource_scope_unavailable"
		case *ast.LoadDataStmt:
			return "sql_copy_tool_unavailable"
		}
		if mysqlReturnsRows(part) {
			// A table read is only a candidate here. Its separate metadata-lock
			// owner must pin and check the actual tables before original use.
			if len(parts) != 1 || !mysqlAIReadCandidate(part) {
				return "sql_query_capability_unavailable"
			}
		}
	}
	return ""
}

type mysqlAISecrets struct{ found bool }

func (v *mysqlAISecrets) Enter(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.TableName:
		v.found = v.found || mysqlSystemDatabase(n.Schema.L)
	case *ast.FuncCallExpr:
		v.found = v.found || n.FnName.L == "load_file"
	case *ast.VariableExpr:
		v.found = v.found || mysqlSecretVariable(n.Name)
	case *ast.CreateUserStmt, *ast.AlterUserStmt, *ast.SetPwdStmt:
		v.found = true
	}
	return node, v.found
}

func (v *mysqlAISecrets) Leave(node ast.Node) (ast.Node, bool) { return node, true }

// The original connection proves the selected database, not authority over
// another explicitly named database or server-wide privilege scope.
func mysqlAIResourceScope(statement, database string) bool {
	parts, err := mysqlStatements(statement)
	if err != nil {
		return false
	}
	objects := mysqlAIScope{database: database}
	for _, part := range parts {
		part.Accept(&objects)
	}
	return !objects.outside
}

type mysqlAIScope struct {
	database string
	outside  bool
}

func (v *mysqlAIScope) Enter(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.TableName:
		v.outside = v.outside || n.Schema.O != "" && n.Schema.O != v.database
	case *ast.FuncCallExpr:
		v.outside = v.outside || n.Schema.O != "" && n.Schema.O != v.database
	case *ast.GrantStmt:
		v.grant(n.Level)
	case *ast.RevokeStmt:
		v.grant(n.Level)
	}
	return node, v.outside
}

func (v *mysqlAIScope) grant(level *ast.GrantLevel) {
	v.outside = v.outside || level == nil || level.Level == ast.GrantLevelGlobal || level.DBName != "" && level.DBName != v.database
}

func (v *mysqlAIScope) Leave(node ast.Node) (ast.Node, bool) { return node, true }

func mysqlAITableFreeRead(node ast.StmtNode) bool {
	if !mysqlReadOnly(node, false) {
		return false
	}
	switch node.(type) {
	case *ast.SelectStmt, *ast.SetOprStmt:
	default:
		return false
	}
	objects := mysqlQueryObjects{}
	node.Accept(&objects)
	return len(objects.tables) == 0 && !objects.secret && !objects.unsupported
}

func mysqlAIReadCandidate(node ast.StmtNode) bool {
	_, _, code := mysqlQueryObjectPlan(node.OriginalText(), false)
	return code == ""
}

func mysqlAIClassification(statement string) (string, string) {
	parts, err := mysqlStatements(statement)
	if err != nil {
		return "unknown", "sql_capability_unavailable"
	}
	read := true
	for _, part := range parts {
		switch node := part.(type) {
		case *ast.DropTableStmt, *ast.DropDatabaseStmt, *ast.TruncateTableStmt, *ast.AlterTableStmt,
			*ast.GrantStmt, *ast.RevokeStmt, *ast.CreateUserStmt, *ast.AlterUserStmt, *ast.DropUserStmt:
			return "dangerous", "sql_destructive_or_security_change"
		case *ast.UpdateStmt:
			if node.Where == nil {
				return "dangerous", "sql_unbounded_write"
			}
		case *ast.DeleteStmt:
			if node.Where == nil {
				return "dangerous", "sql_unbounded_write"
			}
		}
		read = read && mysqlAIReadCandidate(part)
	}
	if read {
		return "read", ""
	}
	return "unknown", "sql_capability_unavailable"
}
