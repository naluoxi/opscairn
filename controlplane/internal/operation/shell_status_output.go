package operation

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// A wrapper's setup has its own exit status. Only an already completed command
// in this request can supply a status that the original script may display.
// Each pipeline branch needs its own completed producer; shell-specific branch
// startup must not be mistaken for an inherited, bound status.
func shellStatusBoundCalls(statements []*syntax.Stmt) map[*syntax.CallExpr]bool {
	bound := map[*syntax.CallExpr]bool{}
	var visitStatements func([]*syntax.Stmt, bool)
	var visitStatement func(*syntax.Stmt, bool)
	visitStatements = func(statements []*syntax.Stmt, available bool) {
		for _, statement := range statements {
			visitStatement(statement, available)
			available = statement.Cmd != nil && !statement.Background && !statement.Coprocess && !statement.Disown
		}
	}
	visitStatement = func(statement *syntax.Stmt, available bool) {
		switch command := statement.Cmd.(type) {
		case *syntax.CallExpr:
			bound[command] = available
		case *syntax.BinaryCmd:
			switch command.Op {
			case syntax.AndStmt, syntax.OrStmt:
				visitStatement(command.X, available)
				visitStatement(command.Y, true)
			case syntax.Pipe:
				visitStatement(command.X, false)
				visitStatement(command.Y, false)
			}
		case *syntax.Subshell:
			visitStatements(command.Stmts, available)
		case *syntax.Block:
			visitStatements(command.Stmts, available)
		}
	}
	visitStatements(statements, false)
	return bound
}

// The prior exit status is numeric display data, not an unresolved execution
// target. Accept it only in echo data or printf arguments after a literal format.
// The returned literal is for classification; the original AST is executed.
func shellStatusOutputArgument(source string, args []*syntax.Word, index int) (string, []*syntax.ParamExp, bool) {
	if index <= 0 || index >= len(args) {
		return "", nil, false
	}
	program, literal := shellSourceWord(source, args[0])
	name, trusted := trustedShellName(program)
	if !literal || !trusted || name != "echo" && name != "printf" {
		return "", nil, false
	}
	if name == "printf" {
		formatIndex := 1
		format, literal := shellSourceWord(source, args[formatIndex])
		if !literal || strings.HasPrefix(format, "-v") {
			return "", nil, false
		}
		if format == "--" {
			formatIndex++
			if formatIndex >= len(args) {
				return "", nil, false
			}
			format, literal = shellSourceWord(source, args[formatIndex])
			if !literal {
				return "", nil, false
			}
		}
		if index <= formatIndex || printfAssignsVariable([]string{"printf", format}) {
			return "", nil, false
		}
	}
	word := args[index]
	var parameters []*syntax.ParamExp
	valid := true
	syntax.Walk(word, func(node syntax.Node) bool {
		if !valid {
			return false
		}
		switch value := node.(type) {
		case nil, *syntax.Word, *syntax.Lit, *syntax.SglQuoted:
			return true
		case *syntax.DblQuoted:
			valid = !value.Dollar
			return valid
		case *syntax.ParamExp:
			valid = value.Param != nil && value.Param.Value == "?" && value.Flags == nil &&
				!value.Excl && !value.Length && !value.Width && !value.IsSet &&
				value.NestedParam == nil && value.Index == nil && value.Slice == nil &&
				value.Repl == nil && value.Names == 0 && value.Exp == nil && len(value.Modifiers) == 0
			if valid {
				parameters = append(parameters, value)
			}
			return false
		default:
			valid = false
			return false
		}
	})
	if !valid || len(parameters) == 0 {
		return "", nil, false
	}
	start, end := int(word.Pos().Offset()), int(word.End().Offset())
	if start < 0 || start >= end || end > len(source) {
		return "", nil, false
	}
	var masked strings.Builder
	for _, parameter := range parameters {
		from, to := int(parameter.Pos().Offset()), int(parameter.End().Offset())
		if from < start || from >= to || to > end {
			return "", nil, false
		}
		masked.WriteString(source[start:from])
		masked.WriteByte('0')
		start = to
	}
	masked.WriteString(source[start:end])
	values, literal := literalCommand(masked.String())
	if !literal || len(values) != 1 {
		return "", nil, false
	}
	return values[0], parameters, true
}
