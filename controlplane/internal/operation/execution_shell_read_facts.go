package operation

import (
	"context"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"mvdan.cc/sh/v3/syntax"
)

func shellReadFact(filename string, facts ShellReviewFacts) (string, bool) {
	for _, fact := range facts.Targets {
		if fact.Path == filename && shellFingerprint(fact.Fingerprint) {
			return fact.Fingerprint, true
		}
	}
	return "", false
}

// Read preparation uses the same resolver and physical checks as consumption.
// It reads metadata only; private contents never become review material.
func ShellReadTargetSnapshotCommand(filename, cwd string) (string, bool) {
	if filename == "" || strings.ContainsRune(filename, 0) || !strings.HasPrefix(cwd, "/") {
		return "", false
	}
	script := shellPathGuard + shellSensitiveGuard + shellIdentityGuard + shellReadIdentityGuard +
		"\n_oc_base=" + quoteShell(cwd) + "\ncd -P \"$_oc_base\" || _oc_deny shell_path_unresolved\n" +
		"_oc_resolve " + quoteShell(filename) + " 1 || exit $?\n_oc_read_check || exit $?\n_oc_read_fingerprint\n"
	return "ENV= BASH_ENV= LD_PRELOAD= LD_LIBRARY_PATH= DYLD_INSERT_LIBRARIES= DYLD_LIBRARY_PATH= /bin/sh -p -c " + quoteShell(script), true
}

func shellReadTargetNames(command, cwd string) ([]string, bool) {
	if plan, ok := planShellCommand(command); ok {
		if plan.Name == "cat" || plan.Name == "grep" || plan.Name == "sed" {
			return plan.Paths, true
		}
		return nil, true
	}
	plan, covered := planReviewShellCommand(command, cwd)
	if !covered {
		plan, covered = planHumanGuardedShellCommand(command, cwd)
		if !covered {
			return nil, true
		}
	}
	if plan.GuardUnavailable {
		return nil, false
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err != nil {
		return nil, false
	}
	var filenames []string
	seen := map[string]bool{}
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		var args []string
		for _, word := range call.Args {
			value, literal := shellSourceWord(command, word)
			if !literal {
				return false
			}
			args = append(args, value)
		}
		var quoted strings.Builder
		writeShellArguments(&quoted, args)
		plan, ok := planShellCommand(quoted.String())
		if !ok || plan.Name != "cat" && plan.Name != "grep" && plan.Name != "sed" {
			return true
		}
		for _, filename := range plan.Paths {
			if !seen[filename] {
				seen[filename] = true
				filenames = append(filenames, filename)
			}
		}
		return true
	})
	return filenames, true
}

func (s *ExecutionService) collectShellReadFacts(ctx context.Context, actor *auth.User, token string, item *managedExecution, command string) ([]ShellTargetReviewFact, error) {
	filenames, covered := shellReadTargetNames(command, item.binding.CWD)
	if !covered {
		return nil, executionFailure("shell_guard_unavailable", "读取目标缺少必要防护，请重新准备")
	}
	var targets []ShellTargetReviewFact
	for _, filename := range filenames {
		probe, ok := ShellReadTargetSnapshotCommand(filename, item.binding.CWD)
		if !ok {
			return nil, executionFailure("shell_path_unverified", "读取目标尚未核实，请重新准备")
		}
		result, err := s.shellFactsProbe(ctx, actor, token, item, "read_target_identity", probe)
		if err != nil {
			return nil, err
		}
		fingerprint, ok := shellProbeFingerprint(result)
		if !ok {
			return nil, executionFailure("shell_path_unverified", "读取目标尚未核实，请重新准备")
		}
		targets = append(targets, ShellTargetReviewFact{Path: filename, Fingerprint: fingerprint})
	}
	return targets, nil
}

// The digest binds the resolved target and physical parent, not its contents.
// It detects replacement before an opened descriptor is used; it is not a
// content sandbox against a process modifying the same inode concurrently.
const shellReadIdentityGuard = `
_oc_read_fingerprint() {
    _oc_parent_identity=$(_oc_file_identity .) || return 1
    _oc_target_identity=${1-}
    if [ -z "$_oc_target_identity" ]; then
        _oc_target_identity=$(_oc_file_identity "./$_oc_leaf") || return 1
    fi
    case "$(/usr/bin/uname -s)" in
        Linux) printf '%s\000' "$_oc_target" "$_oc_parent_identity" "$_oc_target_identity" | /usr/bin/sha256sum ;;
        Darwin) printf '%s\000' "$_oc_target" "$_oc_parent_identity" "$_oc_target_identity" | /usr/bin/shasum -a 256 ;;
        *) return 1 ;;
    esac
}
`
