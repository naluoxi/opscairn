package operation

import (
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func shellPlatformBoundary(command, cwd string) string {
	return shellPlatformBoundaryAtDepth(command, cwd, 0)
}

func shellPlatformBoundaryAtDepth(command, cwd string, depth int) string {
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
		words := make([]string, len(call.Args))
		for index, word := range call.Args {
			words[index], _ = shellSourceWord(command, word)
		}
		if len(words) == 0 {
			return true
		}
		if payload, wrapped := shellWrappedPayload(words); wrapped {
			if nested := shellPlatformBoundaryAtDepth(payload, cwd, depth+1); nested != "" {
				code = nested
				return false
			}
		}
		words = unwrappedShellArguments(words)
		if len(words) == 0 {
			return true
		}
		if plan, ok := planShellArguments(words); ok {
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
				if risk := shellArgumentRisk(FullAccess, current, cwd); risk.Level == "high" {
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
		risk := shellArgumentRisk(FullAccess, base, cwd)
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

func shellExecutionAdmission(command, cwd string) string {
	if strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
		return "shell_syntax_invalid"
	}
	return shellPlatformBoundary(command, cwd)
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
