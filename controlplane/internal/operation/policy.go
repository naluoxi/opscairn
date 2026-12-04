package operation

import (
	"path"
	"strings"
)

type Mode string

const (
	RequestApproval Mode = "request"
	ApproveForMe    Mode = "review"
	FullAccess      Mode = "full"
)

type Risk struct {
	Denied    bool   `json:"denied"`
	Approval  bool   `json:"requires_approval"`
	Mandatory bool   `json:"mandatory"`
	Review    bool   `json:"review,omitempty"`
	Level     string `json:"level,omitempty"`
	Code      string `json:"code,omitempty"`
}

func validMode(mode Mode) bool {
	return mode == RequestApproval || mode == ApproveForMe || mode == FullAccess
}

func policyCode(code string) bool {
	if code == "" || len(code) > 64 {
		return false
	}
	for _, c := range code {
		if c != '_' && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

// literalCommand recognizes a deliberately bounded literal word list. Expansions,
// redirects, compound statements and nested interpreters are outside this parser.
// A literal string containing "rm -rf" is data, not a second command.
func literalCommand(command string) ([]string, bool) {
	return literalShellWords(command, false)
}

func literalShellWords(command string, multiline bool) ([]string, bool) {
	var args []string
	var word strings.Builder
	quote := rune(0)
	started, escape := false, false
	for _, c := range command {
		if c == 0 || c == '\r' || c == '\n' && (!multiline || quote == 0 && !escape) {
			return nil, false
		}
		if escape {
			if c == '\n' && multiline {
				escape = false
				continue
			}
			// POSIX double quotes retain backslashes before ordinary characters.
			if quote == '"' && !strings.ContainsRune("$`\"\\", c) {
				word.WriteRune('\\')
			}
			word.WriteRune(c)
			escape = false
			started = true
			continue
		}
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				word.WriteRune(c)
			}
			continue
		}
		if c == '\\' {
			escape = true
			started = true
			continue
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
			} else if c == '$' || c == '`' {
				return nil, false
			} else {
				word.WriteRune(c)
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			started = true
			continue
		}
		if strings.ContainsRune("$`;|&<>(){}*?[]~#", c) {
			return nil, false
		}
		if c == ' ' || c == '\t' {
			if started {
				args = append(args, word.String())
				word.Reset()
				started = false
			}
			continue
		}
		word.WriteRune(c)
		started = true
	}
	if quote != 0 || escape {
		return nil, false
	}
	if started {
		args = append(args, word.String())
	}
	return args, len(args) > 0
}

func protectedPosition(value, cwd string) bool {
	if sensitiveShellPosition(value, cwd) {
		return true
	}
	if !path.IsAbs(value) {
		value = cwd + "/" + value
	}
	value = strings.ToLower(value)
	for _, candidate := range []string{value, path.Clean(value)} {
		if candidate == "/" {
			return true
		}
		for _, root := range []string{"/etc", "/private/etc", "/boot", "/dev", "/proc", "/sys", "/system", "/library", "/usr", "/bin", "/sbin", "/var/lib/opscairn", "/var/lib/opscairn-agent"} {
			if candidate == root || strings.HasPrefix(candidate, root+"/") {
				return true
			}
		}
	}
	return false
}

func sensitiveShellPosition(value, cwd string) bool {
	if !path.IsAbs(value) {
		value = cwd + "/" + value
	}
	value = strings.ToLower(value)
	for _, candidate := range []string{value, path.Clean(value)} {
		for _, root := range []string{"/etc/shadow", "/etc/gshadow", "/etc/ssl/private", "/private/etc/shadow", "/private/etc/ssl/private"} {
			if candidate == root || strings.HasPrefix(candidate, root+"/") {
				return true
			}
		}
		for _, part := range strings.Split(candidate, "/") {
			switch part {
			case ".ssh", ".aws", ".git", ".agents", ".codex", ".gnupg", ".kube":
				return true
			}
		}
		base := path.Base(candidate)
		if strings.HasPrefix(base, "ssh_host_") && strings.HasSuffix(base, "_key") || strings.HasPrefix(candidate, "/proc/") && (base == "environ" || base == "mem") {
			return true
		}
		switch base {
		case "agent-state.json", ".env", ".netrc", ".pgpass", ".my.cnf", ".bash_history", ".zsh_history", "id_rsa", "id_ed25519", "id_ecdsa", "credentials", "credentials.json", "secrets":
			return true
		}
		if strings.HasPrefix(base, ".env.") || strings.HasPrefix(base, "secrets.") || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".p12") || strings.HasSuffix(base, ".pfx") {
			return true
		}
	}
	return false
}

func shellDeleteScope(value, cwd string) bool {
	if !path.IsAbs(value) {
		value = path.Join(cwd, value)
	}
	value = strings.ToLower(path.Clean(value))
	switch value {
	case "/", "/tmp", "/private/tmp", "/var", "/private/var", "/var/tmp", "/private/var/tmp", "/home", "/users", "/root", "/opt":
		return true
	}
	cwd = strings.ToLower(path.Clean(cwd))
	return cwd == value || strings.HasPrefix(cwd, value+"/")
}

func shellPlanRisk(mode Mode, plan shellCommandPlan, cwd string) Risk {
	if plan.Name == "systemctl" && plan.Write {
		return shellReviewRisk(mode, "shell_service_control")
	}
	if plan.Name != "systemctl" {
		for _, value := range plan.Paths {
			if sensitiveShellPosition(value, cwd) {
				if plan.Write && !platformShellPosition(value, cwd) {
					return shellHumanRisk("protected_path", "high")
				}
				return shellDeniedRisk("protected_path")
			}
			if plan.Write && shellSecurityPosition(value, cwd) {
				return shellHumanRisk("protected_path", "high")
			}
			if plan.Delete && shellDeleteScope(value, cwd) {
				return shellHumanRisk("shell_delete_scope", "high")
			}
			if plan.Write && protectedPosition(value, cwd) {
				return shellReviewRisk(mode, "shell_path_review_required")
			}
		}
	}
	return shellOrdinaryRisk(mode)
}

func shellOrdinaryRisk(mode Mode) Risk {
	switch mode {
	case RequestApproval:
		return Risk{Approval: true, Level: "medium", Code: "approval_required"}
	case ApproveForMe:
		return Risk{Approval: true, Review: true, Level: "medium", Code: "approval_required"}
	default:
		return Risk{Level: "medium"}
	}
}

// A missing static profile is a request for semantic review, not a missing
// execution permission. The reviewer can establish ordinary impact for either
// assisted mode; RequestApproval keeps the user's explicit decision.
func shellReviewRisk(mode Mode, code string) Risk {
	return Risk{Approval: true, Review: mode != RequestApproval, Level: "unknown", Code: code}
}

func shellHumanRisk(code, level string) Risk {
	return Risk{Approval: true, Mandatory: true, Review: true, Level: level, Code: code}
}

func shellDeniedRisk(code string) Risk {
	return Risk{Denied: true, Mandatory: true, Level: "forbidden", Code: code}
}

func printfAssignsVariable(args []string) bool {
	if len(args) < 2 {
		return false
	}
	format := args[1]
	if strings.HasPrefix(format, "-v") {
		return true
	}
	if format == "--" {
		if len(args) < 3 {
			return false
		}
		format = args[2]
	}
	for index := 0; index < len(format); index++ {
		if format[index] != '%' {
			continue
		}
		index++
		if index < len(format) && format[index] == '%' {
			continue
		}
		for index < len(format) && strings.ContainsRune("#-+ '0123456789.*hlLjzt", rune(format[index])) {
			index++
		}
		if index < len(format) && format[index] == 'n' {
			return true
		}
	}
	return false
}

func shellRisk(mode Mode, command, cwd string) Risk {
	return shellRiskWithFacts(mode, command, cwd, ShellReviewFacts{})
}

func shellRiskWithFacts(mode Mode, command, cwd string, facts ShellReviewFacts) Risk {
	if mode == FullAccess {
		return Risk{}
	}
	if code := shellExplicitBoundary(command, cwd); code != "" {
		return shellDeniedRisk(code)
	}
	if code := shellObservedHighRisk(command, cwd); code != "" {
		return shellHumanRisk(code, "high")
	}
	if shellPrintfStateChange(command) {
		return shellReviewRisk(mode, "shell_variable_assignment")
	}
	if plan, ok := planShellCommand(command); ok && plan.Delete {
		if _, owned := ownedShellTarget(plan, facts); !owned {
			return shellReviewRisk(mode, "shell_target_ownership_unverified")
		}
	}
	if plan, ok := planReviewShellCommandWithFacts(command, cwd, facts); ok {
		if plan.GuardUnavailable {
			return shellReviewRisk(mode, "shell_semantic_review_required")
		}
		if plan.PackageOperation || plan.ServiceOperation {
			if mode == RequestApproval {
				return shellOrdinaryRisk(mode)
			}
			// Application commands can require a semantic assessment of the task
			// and impact without inspecting the application's own configuration.
			return Risk{Approval: true, Review: true, Level: "unknown", Code: "approval_required"}
		}
		return shellOrdinaryRisk(mode)
	}
	return literalShellRisk(mode, command, cwd, false)
}

func literalShellRisk(mode Mode, command, cwd string, _ bool) Risk {
	require := func(code string) Risk { return shellReviewRisk(mode, code) }
	args, literal := literalCommand(command)
	if !literal {
		return require("shell_syntax_unresolved")
	}
	name, trusted := trustedShellName(args[0])
	if !trusted {
		return require("shell_executable_untrusted")
	}
	if shellFileMetadataProbe(name, args[1:]) {
		return shellOrdinaryRisk(mode)
	}
	if plan, ok := planShellCommand(command); ok {
		return shellPlanRisk(mode, plan, cwd)
	}
	switch name {
	case "rm", "rmdir":
		for _, value := range args[1:] {
			if value == "--no-preserve-root" {
				return shellHumanRisk("shell_delete", "high")
			}
			if name == "rmdir" && (value == "-p" || value == "--parents") || value != "" && !strings.HasPrefix(value, "-") && shellDeleteScope(value, cwd) {
				return shellHumanRisk("shell_delete_scope", "high")
			}
		}
		return require("shell_delete_review_required")
	case "dd", "mkfs", "wipefs", "shred":
		return shellHumanRisk("shell_disk_write", "high")
	case "sudo", "su":
		if len(args) == 1 || len(args) == 2 && (args[1] == "--help" || args[1] == "--version" || args[1] == "-V" || args[1] == "-h" || args[1] == "-l") {
			return require("shell_identity_review_required")
		}
		return shellHumanRisk("shell_identity_change", "high")
	case "chmod", "chown":
		return shellHumanRisk("shell_permission_change", "high")
	case "kill", "killall", "pkill":
		if len(args) == 1 || len(args) > 1 && (args[1] == "-0" || args[1] == "--help" || args[1] == "--version" || args[1] == "-l" || args[1] == "-L") {
			return require("shell_process_review_required")
		}
		return shellHumanRisk("shell_process_control", "high")
	case "reboot", "shutdown":
		return shellHumanRisk("shell_system_control", "high")
	case "mount", "umount":
		if len(args) == 1 || len(args) == 2 && (args[1] == "-l" || args[1] == "--help" || args[1] == "--version" || args[1] == "-h" || args[1] == "-V") {
			return require("shell_mount_review_required")
		}
		return shellHumanRisk("shell_mount_change", "high")
	case "systemctl":
		return require("shell_service_control")
	case "service":
		return require("shell_service_control")
	}
	if strings.HasPrefix(name, "mkfs.") {
		return shellHumanRisk("shell_disk_write", "high")
	}
	lowRisk := false
	switch name {
	case "pwd", "ls", "id", "whoami", "uname", "echo", "uptime":
		lowRisk = true
	case "date":
		if shellDateMutation(args) {
			return shellHumanRisk("shell_clock_change", "high")
		}
		if !readOnlyDate(args) {
			return require("shell_clock_review_required")
		}
		lowRisk = true
	case "printf":
		if printfAssignsVariable(args) {
			return shellReviewRisk(mode, "shell_variable_assignment")
		}
		lowRisk = true
	case "cd":
		lowRisk = literalShellDirectoryChange(args)
	case "mkdir", "touch":
		for _, value := range args[1:] {
			if strings.HasPrefix(value, "-") {
				continue
			}
			if protectedPosition(value, cwd) {
				return require("protected_path")
			}
		}
		// Unrecognized options cannot be compiled into a bounded remote plan.
		return require("shell_path_unresolved")
	default:
		return require("shell_command_unrecognized")
	}
	if !lowRisk {
		return require("shell_risk_unresolved")
	}
	return shellOrdinaryRisk(mode)
}

func literalShellDirectoryChange(args []string) bool {
	return len(args) == 2 && args[1] != "" && !strings.HasPrefix(args[1], "-")
}

func readOnlyDate(args []string) bool {
	values := args[1:]
	if len(values) > 0 && values[0] == "-u" {
		values = values[1:]
	}
	return len(values) == 0 || len(values) == 1 && strings.HasPrefix(values[0], "+")
}

func shellDateMutation(args []string) bool {
	for _, value := range args[1:] {
		if value == "-s" || value == "--set" || strings.HasPrefix(value, "--set=") {
			return true
		}
		date, seconds, hasSeconds := strings.Cut(value, ".")
		if len(date) != 8 && len(date) != 10 && len(date) != 12 || hasSeconds && (len(seconds) != 2 || strings.Trim(seconds, "0123456789") != "") {
			continue
		}
		if strings.Trim(date, "0123456789") == "" {
			return true
		}
	}
	return false
}
