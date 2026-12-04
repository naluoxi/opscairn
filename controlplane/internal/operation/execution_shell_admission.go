package operation

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Known writes cannot use the opaque-program manual path to shed their target
// guards. This does not infer the effects of arbitrary interpreter source.
func shellKnownEffectNeedsGuard(command string) bool {
	return shellKnownEffectNeedsGuardAtDepth(command, 0)
}

func shellKnownEffectNeedsGuardAtDepth(command string, depth int) bool {
	if depth > 12 {
		return true
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err != nil {
		return true
	}
	pipeInput := map[*syntax.CallExpr]bool{}
	syntax.Walk(file, func(node syntax.Node) bool {
		pipe, ok := node.(*syntax.BinaryCmd)
		if !ok || pipe.Op != syntax.Pipe {
			return true
		}
		call, ok := pipe.Y.Cmd.(*syntax.CallExpr)
		if !ok {
			return true
		}
		for _, redirect := range pipe.Y.Redirs {
			target, literal := shellSourceWord(command, redirect.Word)
			if !literal || redirect.Op != syntax.DplOut || target != "1" && target != "2" ||
				redirect.N != nil && redirect.N.Value != "1" && redirect.N.Value != "2" {
				return true
			}
		}
		pipeInput[call] = true
		return true
	})

	required := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if required {
			return false
		}
		if redirect, ok := node.(*syntax.Redirect); ok && (redirect.Op == syntax.RdrIn || redirect.Op == syntax.DplIn) {
			required = true
		}
		if redirect, ok := node.(*syntax.Redirect); ok && (redirect.Op == syntax.RdrOut || redirect.Op == syntax.AppOut || redirect.Op == syntax.RdrAll || redirect.Op == syntax.AppAll || redirect.Op == syntax.RdrInOut || redirect.Op == syntax.ClbOut) {
			value, literal := shellSourceWord(command, redirect.Word)
			if !literal || value != "/dev/null" {
				required = true
			}
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return !required
		}
		var args []string
		for _, word := range call.Args {
			value, literal := shellSourceWord(command, word)
			if !literal {
				return true
			}
			args = append(args, value)
		}
		args = unwrappedShellArguments(args)
		if len(args) == 0 {
			return true
		}
		if payload, wrapped := shellWrappedPayload(args); wrapped {
			required = shellKnownEffectNeedsGuardAtDepth(payload, depth+1)
			return !required
		}
		name, _ := trustedShellName(args[0])
		if shellFileMetadataProbe(name, args[1:]) {
			return true
		}
		switch name {
		case "rm", "rmdir", "touch", "mkdir", "mv", "cp", "install", "tee", "truncate", "dd", "mkfs", "wipefs", "shred", "chmod", "chown", "mount", "umount", "find":
			required = true
		case "cat", "grep", "head", "tail", "wc", "sort":
			// A known stdin-only filter with an actual pipe input has no file
			// operand to guard. Files and non-pipeline control input still do.
			stdinOnly := reviewableProbeCall(name, args[1:]) || reviewableShellCall(args, "/")
			required = !pipeInput[call] || !stdinOnly
		case "sed":
			// Uncovered sed can write, load files, or execute code. Only the
			// validated read profile may use a compiler supplied above.
			required = true
		}
		required = required || strings.HasPrefix(name, "mkfs.")
		return !required
	})
	return required
}
