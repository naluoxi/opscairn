package dbworkspace

import (
	"strings"
	"unicode/utf8"

	"github.com/antlr4-go/antlr/v4"
	"github.com/bytebase/parser/plsql"
)

type oracleStatement struct {
	SQL             string
	Query           bool
	Label           string
	Control         string
	DDL             bool
	Denied          bool
	ordinaryDML     bool
	unfilteredWrite bool
	node            antlr.Tree
}

type oracleSyntaxErrors struct {
	*antlr.DefaultErrorListener
	invalid bool
}

func (l *oracleSyntaxErrors) SyntaxError(antlr.Recognizer, any, int, int, string, antlr.RecognitionException) {
	l.invalid = true
}

// Use the native PL/SQL grammar, including quoted text and anonymous blocks;
// a semicolon or a leading keyword is not a statement/safety boundary.
func oracleStatements(statement string) ([]oracleStatement, error) {
	if strings.TrimSpace(statement) == "" || len(statement) > 64*1024 || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return nil, ErrInvalid
	}
	errors := &oracleSyntaxErrors{DefaultErrorListener: antlr.NewDefaultErrorListener()}
	lexer := plsql.NewPlSqlLexer(antlr.NewInputStream(statement + "\n;"))
	lexer.RemoveErrorListeners()
	lexer.AddErrorListener(errors)
	stream := antlr.NewCommonTokenStream(lexer, antlr.TokenDefaultChannel)
	parser := plsql.NewPlSqlParser(stream)
	parser.SetVersion12(true)
	parser.RemoveErrorListeners()
	parser.AddErrorListener(errors)
	parser.BuildParseTrees = true
	tree := parser.Sql_script()
	units := tree.AllUnit_statement()
	if errors.invalid || len(units) == 0 || len(units) > MaxReadStatements || len(tree.AllSql_plus_command()) != 0 {
		return nil, ErrQueryCapability
	}
	// ANTLR token offsets count Unicode runes, not UTF-8 bytes. Slicing runes
	// preserves the exact original substring without corrupting non-ASCII SQL.
	runes := []rune(statement)
	tokens := stream.GetAllTokens()
	parts := make([]oracleStatement, 0, len(units))
	for index, unit := range units {
		if index > 0 {
			separator := units[index-1].GetStop().GetTokenType() == plsql.PlSqlLexerSEMICOLON
			for _, token := range tokens[units[index-1].GetStop().GetTokenIndex()+1 : unit.GetStart().GetTokenIndex()] {
				separator = separator || token.GetChannel() == antlr.TokenDefaultChannel && token.GetTokenType() == plsql.PlSqlLexerSEMICOLON
			}
			if !separator {
				return nil, ErrQueryCapability
			}
		}
		start, end := unit.GetStart().GetStart(), unit.GetStop().GetStop()+1
		// The grammar requires a delimiter for some DDL rules. Its synthetic
		// terminal delimiter is parser-only and never becomes dispatched SQL.
		if unit.GetStop().GetTokenType() == plsql.PlSqlLexerSEMICOLON && end > len(runes) {
			end = len(runes)
		}
		if start < 0 || end <= start || end > len(runes) {
			return nil, ErrQueryCapability
		}
		part := oracleStatement{SQL: string(runes[start:end]), Label: "SQL", Denied: true, node: unit}
		if control := unit.Transaction_control_statements(); control != nil {
			if commit := control.Commit_statement(); commit != nil && commit.COMMENT() == nil && commit.Write_clause() == nil && commit.FORCE() == nil && commit.CORRUPT_XID() == nil && commit.CORRUPT_XID_ALL() == nil {
				part.Control = "commit"
			}
			if rollback := control.Rollback_statement(); rollback != nil && rollback.TO() == nil && rollback.FORCE() == nil {
				part.Control = "rollback"
			}
		}
		if dml := unit.Data_manipulation_language_statements(); dml != nil {
			part.Denied = false
			switch {
			case dml.Select_statement() != nil:
				part.Query, part.Label = true, "SELECT"
			case dml.Insert_statement() != nil:
				part.Label = "INSERT"
				insert := dml.Insert_statement().Single_table_insert()
				part.ordinaryDML = insert != nil && insert.Values_clause() != nil
			case dml.Update_statement() != nil:
				part.Label = "UPDATE"
				part.unfilteredWrite = dml.Update_statement().Where_clause() == nil
				part.ordinaryDML = !part.unfilteredWrite
			case dml.Delete_statement() != nil:
				part.Label = "DELETE"
				part.unfilteredWrite = dml.Delete_statement().Where_clause() == nil
				part.ordinaryDML = !part.unfilteredWrite
			case dml.Merge_statement() != nil:
				part.Label = "MERGE"
			default:
				part.Denied = true
			}
			if part.ordinaryDML {
				walkOracle(dml, func(node antlr.Tree) {
					if call, ok := node.(*plsql.General_element_partContext); ok && call.Function_argument() != nil {
						part.ordinaryDML = false
					}
				})
			}
		} else if unit.Create_table() != nil || unit.Alter_table() != nil || unit.Drop_table() != nil || unit.Truncate_table() != nil ||
			unit.Create_index() != nil || unit.Alter_index() != nil || unit.Drop_index() != nil || unit.Create_view() != nil || unit.Drop_view() != nil ||
			unit.Comment_on_column() != nil || unit.Comment_on_table() != nil {
			part.Denied, part.DDL = false, true
		}
		// Procedural code, dynamic SQL and explicit/indirect transaction controls
		// need the native session contract first. SELECT is not assumed harmless:
		// views/functions can use autonomous transactions even under READ ONLY.
		part.Denied = part.Denied || oracleProceduralControl(unit)
		// Some Oracle DDL grammar rules consume their SQL delimiter as part
		// of the unit. It separates script units but is not sent to Oracle as
		// a trailing SQL*Plus terminator. Procedural blocks retain their text.
		if (!part.Denied || part.Control != "") && unit.GetStop().GetTokenType() == plsql.PlSqlLexerSEMICOLON && unit.GetStop().GetStart() < len(runes) {
			part.SQL = string(runes[start:unit.GetStop().GetStart()])
		}
		if part.Control != "" {
			part.Label = strings.ToUpper(part.Control)
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func oracleProceduralControl(node antlr.Tree) bool {
	switch node.(type) {
	case *plsql.Transaction_control_statementsContext, *plsql.Execute_immediateContext,
		*plsql.Function_bodyContext, *plsql.Procedure_bodyContext, *plsql.Anonymous_blockContext:
		return true
	}
	for i := 0; i < node.GetChildCount(); i++ {
		if oracleProceduralControl(node.GetChild(i)) {
			return true
		}
	}
	return false
}

func oraclePlan(statement string) (SQLPlan, error) {
	parts, err := oracleStatements(statement)
	if err != nil {
		return SQLPlan{}, err
	}
	plan := SQLPlan{}
	for _, part := range parts {
		step := SQLStep{SQL: part.SQL, Kind: "sql"}
		if part.Control != "" {
			plan.HasControls = true
			step.Kind = part.Control
		} else if part.Denied {
			plan.HasControls = true
			step.Kind = "unsupported"
			step.Message = "当前 Oracle 会话尚不支持此语句或事务选项；后续语句未执行。"
		}
		plan.Steps = append(plan.Steps, step)
	}
	return plan, nil
}

func oracleEmptyEnd(parts []oracleStatement) string {
	if len(parts) == 1 {
		return parts[0].Control
	}
	return ""
}
