package operation

import (
	"path"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// ShellReviewFacts is collected after resource authorization. It must never be
// populated from the assistant's tool parameters. Fingerprints detect changes;
// they do not prove ordinary impact, ownership, or task authorization.
type ShellReviewFacts struct {
	Targets []ShellTargetReviewFact `json:"targets,omitempty"`
}

func shellFingerprint(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

// This pass does not infer safety from raw text. It finds explicit prohibited
// targets and secret channels even when the AST is outside the enabled subset.
// Unknown syntax remains eligible for independent review.
func shellExplicitBoundary(command, cwd string) string {
	return shellExplicitBoundaryAtDepth(command, cwd, 0, true)
}

// Private output already has a separate literal-secret/template admission.
// Runtime credential variable references are allowed there, while the same
// explicit platform and sensitive file targets remain prohibited.
func shellPlatformBoundary(command, cwd string) string {
	return shellExplicitBoundaryAtDepth(command, cwd, 0, false)
}

func shellExplicitBoundaryAtDepth(command, cwd string, depth int, checkSecrets bool) string {
	if depth > 12 {
		return ""
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return ""
	}
	code := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		if code != "" {
			return false
		}
		if parameter, ok := node.(*syntax.ParamExp); ok && checkSecrets && parameter.Param != nil && shellSecretName(parameter.Param.Value) {
			code = "shell_secret_channel"
			return false
		}
		if redirect, ok := node.(*syntax.Redirect); ok {
			if filename, literal := shellSourceWord(command, redirect.Word); literal && (platformShellPosition(filename, cwd) || (redirect.Op == syntax.RdrIn || redirect.Op == syntax.RdrInOut) && sensitiveShellPosition(filename, cwd)) {
				code = "protected_path"
				return false
			}
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		for _, assignment := range call.Assigns {
			if checkSecrets && assignment.Name != nil && shellSecretName(assignment.Name.Value) {
				code = "shell_secret_channel"
				return false
			}
		}
		words := make([]string, 0, len(call.Args))
		for _, word := range call.Args {
			start, end := int(word.Pos().Offset()), int(word.End().Offset())
			if start < 0 || start >= end || end > len(command) {
				continue
			}
			args, literal := literalCommand(command[start:end])
			if !literal || len(args) != 1 {
				words = append(words, "")
				continue
			}
			value := args[0]
			words = append(words, value)
			if key, _, assignment := strings.Cut(value, "="); checkSecrets && assignment && shellSecretName(key) {
				code = "shell_secret_channel"
				return false
			}
		}
		if len(words) == 0 {
			return true
		}
		if payload, wrapped := shellWrappedPayload(words); wrapped {
			if nested := shellExplicitBoundaryAtDepth(payload, cwd, depth+1, checkSecrets); nested != "" {
				code = nested
				return false
			}
		}
		words = unwrappedShellArguments(words)
		if len(words) == 0 {
			return true
		}
		var quoted strings.Builder
		writeShellArguments(&quoted, words)
		if plan, ok := planShellCommand(quoted.String()); ok {
			for _, filename := range plan.Paths {
				if plan.Name != "systemctl" && (platformShellPosition(filename, cwd) || !plan.Write && sensitiveShellPosition(filename, cwd)) {
					code = "protected_path"
					return false
				}
			}
		}
		name, _ := trustedShellName(words[0])
		if name == "cp" || name == "mv" || name == "install" || name == "tee" || name == "truncate" || name == "rm" || name == "rmdir" {
			for index, filename := range words[1:] {
				if filename == "" || strings.HasPrefix(filename, "-") {
					continue
				}
				if platformShellPosition(filename, cwd) || (name == "cp" || name == "install" || name == "mv") && index < len(words)-2 && sensitiveShellPosition(filename, cwd) {
					code = "protected_path"
					return false
				}
			}
		}
		if name == "head" || name == "tail" || name == "wc" || name == "sort" {
			for _, filename := range words[1:] {
				if name == "sort" && strings.HasPrefix(filename, "--files0-from=") {
					filename = strings.TrimPrefix(filename, "--files0-from=")
				}
				if !strings.HasPrefix(filename, "-") && filename != "" && sensitiveShellPosition(filename, cwd) {
					code = "protected_path"
					return false
				}
			}
		}
		return true
	})
	return code
}

func shellSecretName(name string) bool {
	return secretExecutionField(name) || strings.EqualFold(name, "AWS_ACCESS_KEY_ID")
}

func platformShellPosition(value, cwd string) bool {
	if !path.IsAbs(value) {
		value = path.Join(cwd, value)
	}
	value = strings.ToLower(path.Clean(value))
	for _, root := range []string{"/var/lib/opscairn", "/var/lib/opscairn-agent"} {
		if value == root || strings.HasPrefix(value, root+"/") {
			return true
		}
	}
	for _, part := range strings.Split(value, "/") {
		if part == ".agents" || part == ".codex" {
			return true
		}
	}
	return path.Base(value) == "agent-state.json"
}

func shellPrintfStateChange(command string) bool {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	changed := false
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || changed {
			return !changed
		}
		var args []string
		for _, word := range call.Args {
			start, end := int(word.Pos().Offset()), int(word.End().Offset())
			if start < 0 || start >= end || end > len(command) {
				return true
			}
			values, literal := literalCommand(command[start:end])
			if !literal || len(values) != 1 {
				return true
			}
			args = append(args, values[0])
		}
		if len(args) > 0 {
			name, _ := trustedShellName(args[0])
			changed = name == "printf" && printfAssignsVariable(args)
		}
		return !changed
	})
	return changed
}

// These are explicit effects, not an allowlist of supported applications.
// Missing argument/AST knowledge leaves the request for review; it never proves
// that an operation is ordinary or makes it ineligible for automatic review.
func shellObservedHighRisk(command, cwd string) string {
	return shellObservedHighRiskAtDepth(command, cwd, 0)
}

func shellObservedHighRiskAtDepth(command, cwd string, depth int) string {
	if depth > 12 {
		return ""
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return ""
	}
	code := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		if code != "" {
			return false
		}
		if redirect, ok := node.(*syntax.Redirect); ok && (redirect.Op == syntax.RdrOut || redirect.Op == syntax.AppOut || redirect.Op == syntax.RdrAll || redirect.Op == syntax.AppAll || redirect.Op == syntax.ClbOut || redirect.Op == syntax.RdrInOut) {
			if filename, literal := shellSourceWord(command, redirect.Word); literal && filename != "/dev/null" && shellSecurityPosition(filename, cwd) {
				code = "protected_path"
				return false
			}
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		args := make([]string, len(call.Args))
		for index, word := range call.Args {
			args[index], _ = shellSourceWord(command, word)
		}
		if args[0] == "" {
			return true
		}
		if payload, wrapped := shellWrappedPayload(args); wrapped {
			code = shellObservedHighRiskAtDepth(payload, cwd, depth+1)
			if code != "" {
				return false
			}
		}
		for current, depth := args, 0; len(current) > 0 && depth < 12; depth++ {
			name, _ := trustedShellName(current[0])
			if name == "sudo" || name == "su" {
				var quoted strings.Builder
				writeShellArguments(&quoted, current)
				if risk := literalShellRisk(FullAccess, quoted.String(), cwd, false); risk.Level == "high" {
					code = risk.Code
					return false
				}
			}
			next, wrapped := unwrapShellArguments(current)
			if !wrapped {
				break
			}
			current = next
		}
		base := unwrappedShellArguments(args)
		if len(base) == 0 {
			return true
		}
		name, _ := trustedShellName(base[0])
		switch name {
		case "cp", "mv", "install", "touch", "mkdir", "truncate", "tee", "sed":
			for _, arg := range base[1:] {
				if strings.HasPrefix(arg, "/") && shellSecurityPosition(arg, cwd) {
					code = "protected_path"
					return false
				}
			}
		}
		switch name {
		case "iptables", "ip6tables":
			for _, arg := range base[1:] {
				if arg == "-A" || arg == "-I" || arg == "-D" || arg == "-R" || arg == "-P" || arg == "-F" || arg == "-X" ||
					arg == "--append" || arg == "--insert" || arg == "--delete" || arg == "--replace" || arg == "--policy" || arg == "--flush" || arg == "--delete-chain" {
					code = "shell_security_change"
					return false
				}
			}
		case "nft":
			if len(base) > 1 && (base[1] == "add" || base[1] == "delete" || base[1] == "flush" || base[1] == "replace") {
				code = "shell_security_change"
				return false
			}
		case "ufw":
			if len(base) > 1 && (base[1] == "allow" || base[1] == "deny" || base[1] == "disable" || base[1] == "reset" || base[1] == "delete") {
				code = "shell_security_change"
				return false
			}
		}
		var quoted strings.Builder
		writeShellArguments(&quoted, base)
		risk := literalShellRisk(FullAccess, quoted.String(), cwd, false)
		if risk.Level == "high" {
			code = risk.Code
		}
		return code == ""
	})
	return code
}

// Application configuration is evaluated by the reviewer. These paths instead
// alter system identities, authentication, persistence, or installed programs.
func shellSecurityPosition(value, cwd string) bool {
	if !path.IsAbs(value) {
		value = path.Join(cwd, value)
	}
	value = strings.ToLower(path.Clean(value))
	for _, root := range []string{"/boot", "/dev", "/sys", "/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/local/bin", "/usr/local/sbin", "/etc/shadow", "/etc/gshadow", "/etc/passwd", "/etc/group", "/etc/sudoers", "/etc/sudoers.d", "/etc/pam.d", "/etc/security", "/etc/ssh", "/etc/systemd", "/etc/init.d", "/etc/cron.d", "/etc/cron.daily", "/etc/cron.hourly", "/etc/cron.weekly", "/etc/cron.monthly", "/etc/crontab", "/etc/rc.local"} {
		if value == root || strings.HasPrefix(value, root+"/") || strings.HasPrefix(value, "/private"+root+"/") || value == "/private"+root {
			return true
		}
	}
	return path.Base(value) == "authorized_keys"
}

// Shell admission enforces explicit platform and secret boundaries. Program
// names, arguments, expansions and parser coverage do not grant or withhold
// review eligibility: they retain their normal meaning in the original shell.
func shellExecutionAdmission(command, cwd string) string {
	if strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
		return "shell_syntax_invalid"
	}
	return shellExplicitBoundary(command, cwd)
}

func shellSourceWord(command string, word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	start, end := int(word.Pos().Offset()), int(word.End().Offset())
	if start < 0 || start >= end || end > len(command) {
		return "", false
	}
	args, literal := literalShellWords(command[start:end], true)
	if !literal || len(args) != 1 {
		return "", false
	}
	return args[0], true
}

// ShellTargetReviewFact binds a supported human-reviewed file operation to the
// same physical target and parent that were inspected after authorization.
type ShellTargetReviewFact struct {
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint"`
	Owned       bool   `json:"owned,omitempty"`
}

func ownedShellTarget(plan shellCommandPlan, facts ShellReviewFacts) (*ShellTargetReviewFact, bool) {
	if !plan.Delete || len(plan.Paths) != 1 {
		return nil, false
	}
	for index := range facts.Targets {
		fact := &facts.Targets[index]
		if fact.Path == plan.Paths[0] && fact.Owned && shellFingerprint(fact.Fingerprint) {
			return fact, true
		}
	}
	return nil, false
}

func humanShellTargetPlan(plan shellCommandPlan) bool {
	return plan.Write && len(plan.Paths) == 1 && (plan.Name == "touch" || plan.Name == "rm" || plan.Name == "rmdir")
}

// ShellTargetSnapshotCommand intentionally excludes creation, symlink leaves,
// devices, and multi-target operations. Its digest contains physical paths and
// metadata, never file contents. Failure is a missing prerequisite, not a reason
// to run the unguarded original command after a human click.
func ShellTargetSnapshotCommand(command, cwd string) (string, bool) {
	plan, ok := planShellCommand(command)
	if !ok || !humanShellTargetPlan(plan) || platformShellPosition(plan.Paths[0], cwd) {
		return "", false
	}
	var script strings.Builder
	script.WriteString(shellPathGuard + shellSensitiveGuard + shellIdentityGuard + shellHumanTargetGuard)
	script.WriteString("\n_oc_base=" + quoteShell(cwd) + "\ncd -P \"$_oc_base\" || _oc_deny shell_path_unresolved\n")
	follow := 1
	if plan.Delete {
		follow = 0
	}
	scriptText := script.String()
	return "ENV= BASH_ENV= LD_PRELOAD= LD_LIBRARY_PATH= DYLD_INSERT_LIBRARIES= DYLD_LIBRARY_PATH= /bin/sh -p -c " +
		quoteShell(scriptText+"\n_oc_resolve "+quoteShell(plan.Paths[0])+" "+strconv.Itoa(follow)+" || exit $?\n_oc_human_target_check\n_oc_target_fingerprint\n"), true
}

const shellHumanTargetGuard = `
_oc_platform_target() {
    case "$(_oc_fold "$1")/" in
        */var/lib/opscairn/*|*/var/lib/opscairn-agent/*|*/.codex/*|*/.agents/*|*/agent-state.json/)
            return 0 ;;
    esac
    return 1
}

_oc_human_target_check() {
    _oc_platform_target "$_oc_target" && _oc_deny protected_path
    [ ! -L "./$_oc_leaf" ] || _oc_deny shell_path_unresolved
    [ -f "./$_oc_leaf" ] || [ -d "./$_oc_leaf" ] || _oc_deny shell_path_unresolved
}

_oc_creation_fingerprint() {
    [ ! -e "./$_oc_leaf" ] && [ ! -L "./$_oc_leaf" ] || _oc_deny shell_path_changed
    _oc_parent_identity=$(_oc_file_identity .) || return 1
    case "$(/usr/bin/uname -s)" in
        Linux) printf '%s\000' "$_oc_target" "$_oc_parent_identity" absent | /usr/bin/sha256sum ;;
        Darwin) printf '%s\000' "$_oc_target" "$_oc_parent_identity" absent | /usr/bin/shasum -a 256 ;;
        *) return 1 ;;
    esac
}

_oc_target_fingerprint() {
    _oc_parent_identity=$(_oc_file_identity .) || return 1
    _oc_target_identity=$(_oc_file_identity "./$_oc_leaf") || return 1
    _oc_kind=file
    [ ! -d "./$_oc_leaf" ] || _oc_kind=directory
    case "$(/usr/bin/uname -s)" in
        Linux) printf '%s\000' "$_oc_target" "$_oc_parent_identity" "$_oc_target_identity" "$_oc_kind" | /usr/bin/sha256sum ;;
        Darwin) printf '%s\000' "$_oc_target" "$_oc_parent_identity" "$_oc_target_identity" "$_oc_kind" | /usr/bin/shasum -a 256 ;;
        *) return 1 ;;
    esac
}
`

func shellDatabaseClient(args []string) bool {
	args = unwrappedShellArguments(args)
	if len(args) == 0 {
		return false
	}
	name, _ := trustedShellName(args[0])
	switch name {
	case "psql", "mysql", "mariadb", "mysqladmin", "mariadb-admin", "pg_dump", "pg_dumpall", "pg_restore", "mysqldump", "mariadb-dump":
		if _, trusted := trustedShellName(args[0]); trusted && shellDatabaseVersionProbe(name, args[1:]) {
			return false
		}
		return true
	}
	if payload, wrapped := shellWrappedPayload(args); wrapped {
		return shellExecutionAdmission(payload, "/") == "shell_database_endpoint_unverified"
	}
	return false
}

func shellDatabaseVersionProbe(name string, args []string) bool {
	if len(args) != 1 || args[0] != "--version" && args[0] != "-V" {
		return false
	}
	switch name {
	case "psql", "mysql", "mariadb", "mysqladmin", "mariadb-admin", "pg_dump", "pg_dumpall", "pg_restore", "mysqldump", "mariadb-dump", "mariadbd", "mysqld":
		return true
	default:
		return false
	}
}

func shellWrappedPayload(args []string) (string, bool) {
	args = unwrappedShellArguments(args)
	if len(args) < 3 {
		return "", false
	}
	name, _ := trustedShellName(args[0])
	switch name {
	case "sh", "bash", "dash", "zsh", "ksh":
		if args[1] == "-c" || args[1] == "-lc" || args[1] == "-ec" {
			return args[2], true
		}
	case "su":
		for index, arg := range args[1:] {
			if (arg == "-c" || arg == "--command") && index+2 < len(args) {
				return args[index+2], true
			}
		}
	}
	return "", false
}

func unwrappedShellArguments(args []string) []string {
	next, wrapped := unwrapShellArguments(args)
	if !wrapped {
		return next
	}
	return unwrappedShellArguments(next)
}

func unwrapShellArguments(args []string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	name, _ := trustedShellName(args[0])
	index := 1
	switch name {
	case "env":
		for index < len(args) {
			value := args[index]
			if value == "-i" || value == "--ignore-environment" || value == "--" || strings.Contains(value, "=") {
				index++
				continue
			}
			if value == "-u" || value == "--unset" {
				index += 2
				continue
			}
			break
		}
	case "command":
		if len(args) > 1 && (args[1] == "-v" || args[1] == "-V") {
			return nil, false
		}
		if len(args) > 1 && args[1] == "--" {
			index++
		}
	case "sudo":
		for index < len(args) && strings.HasPrefix(args[index], "-") {
			option := args[index]
			index++
			if option == "--" {
				break
			}
			if option == "-u" || option == "--user" || option == "-g" || option == "--group" || option == "-h" || option == "--host" || option == "-D" || option == "--chdir" || option == "-R" || option == "--chroot" || option == "-r" || option == "--role" || option == "-t" || option == "--type" || option == "-p" || option == "--prompt" || option == "-C" || option == "--close-from" || option == "-T" || option == "--command-timeout" {
				index++
			}
		}
	case "timeout":
		for index < len(args) && strings.HasPrefix(args[index], "-") {
			option := args[index]
			index++
			if option == "-s" || option == "--signal" || option == "-k" || option == "--kill-after" {
				index++
			}
		}
		index++ // duration
	default:
		return args, false
	}
	if index >= len(args) {
		return nil, false
	}
	return args[index:], true
}

func shellTargetCreationPlan(plan shellCommandPlan) bool {
	return len(plan.Paths) == 1 && (plan.Name == "touch" && !containsShellOption(plan.Options, "-c") ||
		plan.Name == "mkdir" && !containsShellOption(plan.Options, "-p"))
}

func ShellTargetCreationSnapshotCommand(command, cwd string) (string, bool) {
	plan, ok := planShellCommand(command)
	if !ok || !shellTargetCreationPlan(plan) || protectedPosition(plan.Paths[0], cwd) {
		return "", false
	}
	script := shellPathGuard + shellSensitiveGuard + shellIdentityGuard + shellHumanTargetGuard +
		"\n_oc_base=" + quoteShell(cwd) + "\ncd -P \"$_oc_base\" || _oc_deny shell_path_unresolved\n" +
		"_oc_resolve " + quoteShell(plan.Paths[0]) + " 1 || exit $?\n" +
		"_oc_protected_write \"$_oc_target\" && _oc_deny protected_path\n_oc_creation_fingerprint\n"
	return "ENV= BASH_ENV= LD_PRELOAD= LD_LIBRARY_PATH= DYLD_INSERT_LIBRARIES= DYLD_LIBRARY_PATH= /bin/sh -p -c " + quoteShell(script), true
}

func shellWrapperUnbound(args []string) bool {
	if len(args) == 0 {
		return false
	}
	name, _ := trustedShellName(args[0])
	if name == "env" {
		index := 1
		for index < len(args) {
			if args[index] == "--" {
				index++
				break
			}
			if strings.HasPrefix(args[index], "-") {
				return true
			}
			key, _, assignment := strings.Cut(args[index], "=")
			if !assignment {
				break
			}
			switch key {
			case "PATH", "CDPATH", "IFS", "ENV", "BASH_ENV", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH":
				return true
			}
			index++
		}
		return index < len(args) && shellWrapperUnbound(args[index:])
	}
	if name == "sudo" || name == "timeout" || name == "command" {
		unwrapped, wrapped := unwrapShellArguments(args)
		return wrapped && shellWrapperUnbound(unwrapped)
	}
	return false
}
