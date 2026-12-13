package operation

import (
	"strings"

	"github.com/naluoxi/opscairn/proto/execution"
)

// Older operations may still return diagnostics from a compiled dispatch.
func shellGuardResult(result execution.Result, command, guarded string, compound bool) map[string]any {
	payload := map[string]any{"result": result}
	if guarded == "" || !result.OutcomeKnown {
		return payload
	}
	const marker = "\x1eopscairn-denied:"
	code := ""
	var diagnostic strings.Builder
	for _, line := range strings.SplitAfter(result.Stderr, "\n") {
		index := strings.Index(line, marker)
		if index >= 0 && strings.HasSuffix(line, "\n") {
			candidate := strings.TrimSuffix(strings.TrimSuffix(line[index+len(marker):], "\n"), "\r")
			switch candidate {
			case "protected_path", "shell_path_unresolved", "shell_path_unverified", "shell_path_changed", "shell_delete_scope", "shell_service_changed", "shell_package_changed":
				code = candidate
				diagnostic.WriteString(line[:index])
				continue
			}
		}
		diagnostic.WriteString(line)
	}
	if code == "" {
		if compound && result.Truncated {
			payload["guard_unverified"], payload["code"] = true, "shell_guard_unverified"
		}
		return payload
	}
	result.Stderr = diagnostic.String()
	payload["result"] = result
	payload["denied"], payload["code"] = true, code
	if plan, ok := planShellCommand(command); ok && plan.Write {
		// A late filesystem change can stop a later operand after an earlier
		// operand has completed. Do not report the whole invocation as unused.
		payload["partial_effects_possible"] = true
	}
	return payload
}

func shellGuardFailed(payload map[string]any) bool {
	return payload["denied"] == true || payload["guard_unverified"] == true
}

func quoteShell(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
