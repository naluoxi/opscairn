package operation

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Metadata has no file operand or mutation to bind. Only a complete standalone
// long flag is accepted: short flags such as sort -V may have another meaning.
func shellFileMetadataProbe(name string, args []string) bool {
	if len(args) != 1 || args[0] != "--help" && args[0] != "--version" {
		return false
	}
	switch name {
	case "rm", "rmdir", "touch", "mkdir", "mv", "cp", "install", "tee", "truncate", "dd", "mkfs", "wipefs", "shred", "chmod", "chown", "mount", "umount", "find", "cat", "grep", "head", "tail", "wc", "sort", "sed":
		return true
	}
	return false
}

func planHumanGuardedShellCommand(command, cwd string) (shellReviewPlan, bool) {
	return planShellCommandForReview(command, cwd, ShellReviewFacts{}, false, true)
}

func planHumanGuardedShellCommandWithFacts(command, cwd string, facts ShellReviewFacts) (shellReviewPlan, bool) {
	return planShellCommandForReview(command, cwd, facts, true, true)
}

// This limits the legacy guarded compiler, not the generic execution tool.
// A missing compiler profile leaves current Shell calls eligible for semantic
// review and original-source dispatch in their existing session.
func (c *shellReviewCheck) opaqueCall(args []string) bool {
	if !c.human || len(args) == 0 {
		return false
	}
	name, _ := trustedShellName(args[0])
	if strings.HasPrefix(name, "_oc_") || name == "printf" && printfAssignsVariable(args) || shellDatabaseClient(args) || shellWrapperUnbound(args) {
		return false
	}
	switch name {
	case "cd", "set", "export", "unset", "readonly", "eval", ".", "source", "exec", "read", "trap", "exit", "return",
		"shift", "break", "continue", "wait", "getopts", "umask", "typeset", "local", "declare", "alias", "unalias", "hash", "enable", "builtin", "command":
		return false
	}
	var literal strings.Builder
	writeShellArguments(&literal, args)
	if shellKnownEffectNeedsGuard(literal.String()) {
		return false
	}
	c.opaque = true
	return true
}

func shellGuardFailureCode(command string) string {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err == nil && (len(file.Stmts) > 1 || len(file.Stmts) == 1 && shellCompoundStatement(file.Stmts[0])) {
		return "shell_guard_split_required"
	}
	return "shell_guard_unavailable"
}

func shellCompoundStatement(statement *syntax.Stmt) bool {
	switch statement.Cmd.(type) {
	case *syntax.BinaryCmd, *syntax.Block, *syntax.Subshell, *syntax.IfClause, *syntax.ForClause, *syntax.WhileClause, *syntax.CaseClause:
		return true
	}
	return false
}
