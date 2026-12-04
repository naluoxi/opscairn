package operation

import (
	"bytes"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Static profiles identify known ordinary fast paths. Their legacy compilation
// helpers do not restrict generic Shell review or replace the current request's
// original source at dispatch.
func reviewableShellCommand(command, cwd string) bool {
	_, ok := planReviewShellCommand(command, cwd)
	return ok
}

type shellReviewPlan struct {
	DispatchCommand  string
	Isolated         bool
	Guarded          bool
	ShellOptions     bool
	PackageOperation bool
	ServiceOperation bool
	GuardUnavailable bool
}

func planReviewShellCommand(command, cwd string) (shellReviewPlan, bool) {
	return planReviewShellCommandBound(command, cwd, ShellReviewFacts{}, false)
}

func planReviewShellCommandWithFacts(command, cwd string, facts ShellReviewFacts) (shellReviewPlan, bool) {
	return planReviewShellCommandBound(command, cwd, facts, true)
}

func planReviewShellCommandBound(command, cwd string, facts ShellReviewFacts, requireReadFacts bool) (shellReviewPlan, bool) {
	return planShellCommandForReview(command, cwd, facts, requireReadFacts, false)
}

func planShellCommandForReview(command, cwd string, facts ShellReviewFacts, requireReadFacts, human bool) (shellReviewPlan, bool) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return shellReviewPlan{}, false
	}
	check := shellReviewCheck{
		source: command, cwd: cwd, facts: facts, requireReadFacts: requireReadFacts,
		statusCalls: shellStatusBoundCalls(file.Stmts), human: human,
	}
	if !check.statements(file.Stmts, 0) || check.isolate && check.changesCWD || human && (check.changesCWD || !check.opaque) {
		return shellReviewPlan{}, false
	}
	// Literal ordinary commands run independently of inherited functions and
	// command lookup state. Requests that change the parent CWD retain it.
	if !check.changesCWD {
		check.isolate = true
	}
	plan := shellReviewPlan{
		Isolated: check.isolate, Guarded: check.guarded, ShellOptions: check.shellOptions,
		PackageOperation: check.packageOperation, ServiceOperation: check.serviceOperation,
	}
	if !check.isolate {
		return plan, true
	}
	var body bytes.Buffer
	if syntax.NewPrinter().Print(&body, file) != nil {
		return shellReviewPlan{}, false
	}
	var script strings.Builder
	script.WriteString("PATH=/usr/sbin:/usr/bin:/sbin:/bin\nexport PATH\nCDPATH=\nexport CDPATH\nunset ENV BASH_ENV\nexec 3>&2\n")
	script.WriteString("_oc_deny() { printf '\\036opscairn-denied:%s\\n' \"$1\" >&3; exit 125; }\n")
	script.WriteString("cd -P " + quoteShell(cwd) + " || _oc_deny shell_path_unresolved\n")
	// Pin the real character device once. Redirections duplicate this descriptor
	// and standalone filters receive EOF instead of the Agent's protocol stdin.
	script.WriteString(shellIdentityGuard)
	script.WriteString("[ ! -L /dev/null ] && [ -c /dev/null ] || _oc_deny shell_path_changed\n")
	script.WriteString("_oc_null=$(_oc_file_identity /dev/null) || _oc_deny shell_path_changed\nexec 9<>/dev/null || _oc_deny shell_path_changed\n")
	script.WriteString("[ -c /dev/fd/9 ] && [ \"$_oc_null\" = \"$(_oc_file_identity /dev/fd/9)\" ] || _oc_deny shell_path_changed\nexec 0<&9\n")
	script.WriteString(body.String())
	plan.DispatchCommand = "ENV= BASH_ENV= LD_PRELOAD= LD_LIBRARY_PATH= DYLD_INSERT_LIBRARIES= DYLD_LIBRARY_PATH= /bin/sh -p -c " + quoteShell(script.String())
	if len(plan.DispatchCommand) > 64*1024 {
		plan.DispatchCommand, plan.GuardUnavailable = "", true
	}
	return plan, true
}

type shellReviewCheck struct {
	source           string
	cwd              string
	calls            int
	isolate          bool
	guarded          bool
	shellOptions     bool
	changesCWD       bool
	facts            ShellReviewFacts
	packageOperation bool
	serviceOperation bool
	requireReadFacts bool
	statusCalls      map[*syntax.CallExpr]bool
	human            bool
	opaque           bool
}

func (c *shellReviewCheck) statements(statements []*syntax.Stmt, depth int) bool {
	for _, statement := range statements {
		if !c.statement(statement, depth) {
			return false
		}
	}
	return true
}

func (c *shellReviewCheck) statement(statement *syntax.Stmt, depth int) bool {
	if depth > 16 || statement.Background || statement.Coprocess || statement.Disown {
		return false
	}
	for _, redirect := range statement.Redirs {
		if redirect.Op == syntax.Hdoc && (redirect.N == nil || redirect.N.Value == "0") && c.literalHeredoc(redirect) {
			c.isolate = true
			continue
		}
		// File redirects need the same physical-path guard as file operations.
		// Only ordinary stdout/stderr duplication can keep the original script.
		value, ok := c.word(redirect.Word)
		if ok && value == "/dev/null" && (redirect.Op == syntax.RdrOut || redirect.Op == syntax.AppOut) &&
			(redirect.N == nil || redirect.N.Value == "1" || redirect.N.Value == "2") {
			c.isolate, c.guarded = true, true
			redirect.Op = syntax.DplOut
			redirect.Word = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: "9"}}}
			continue
		}
		if !ok || redirect.Op != syntax.DplOut || value != "1" && value != "2" ||
			redirect.N != nil && redirect.N.Value != "1" && redirect.N.Value != "2" {
			return false
		}
	}
	switch command := statement.Cmd.(type) {
	case *syntax.CallExpr:
		c.calls++
		if c.calls > 32 || len(command.Args) == 0 {
			return false
		}
		for _, assignment := range command.Assigns {
			value, ok := c.word(assignment.Value)
			if !ok || assignment.Name == nil || assignment.Append || assignment.Naked || assignment.Index != nil ||
				assignment.Array != nil || !reviewableShellEnvironment(assignment.Name.Value, value) {
				return false
			}
		}
		args := make([]string, 0, len(command.Args))
		for index, word := range command.Args {
			value, ok := c.word(word)
			if !ok && c.statusCalls[command] {
				value, _, ok = shellStatusOutputArgument(c.source, command.Args, index)
			}
			if !ok {
				return false
			}
			args = append(args, value)
		}
		name, trusted := trustedShellName(args[0])
		if args[0] == "/usr/sbin/ip" || args[0] == "/sbin/ip" || args[0] == "/usr/sbin/ss" || args[0] == "/sbin/ss" {
			trusted = true
		}
		if (name == "mariadbd" || name == "mysqld") && shellDatabaseVersionProbe(name, args[1:]) &&
			(args[0] == "/usr/sbin/"+name || args[0] == "/sbin/"+name) {
			trusted = true
		}
		if !trusted {
			return c.opaqueCall(args)
		}
		if name == "set" && len(args) == 2 && (args[1] == "-e" || args[1] == "+e") && len(command.Assigns) == 0 {
			c.isolate, c.shellOptions = true, true
			return true
		}
		var quoted strings.Builder
		writeShellArguments(&quoted, args)
		if plan, ok := planShellCommand(quoted.String()); ok {
			if plan.Name == "systemctl" && plan.Write {
				c.serviceOperation = true
			} else if plan.Write || shellPlanRisk(ApproveForMe, plan, c.cwd).Mandatory {
				return false
			}
			if len(command.Assigns) != 0 || shellPlanRisk(ApproveForMe, plan, c.cwd).Denied {
				return false
			}
			guarded := compileShellPlanBound(plan, c.cwd, true, c.facts, c.requireReadFacts)
			compiled, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(guarded), "")
			if err != nil || len(compiled.Stmts) != 1 {
				return false
			}
			statement.Cmd = compiled.Stmts[0].Cmd
			c.isolate, c.guarded = true, true
			return true
		}
		if name == "cd" {
			c.changesCWD = true
		}
		if reviewableProbeCall(name, args[1:]) {
			c.isolate = true
			return true
		}
		if !reviewableShellCall(args, c.cwd) {
			return c.opaqueCall(args)
		}
		base := args
		if name == "env" {
			index := 1
			for index < len(args) && strings.Contains(args[index], "=") {
				index++
			}
			base = args[index:]
		}
		baseName, _ := trustedShellName(base[0])
		if baseName == "wc" || baseName == "grep" || baseName == "cat" {
			c.isolate = true
		}
		if baseName == "apt" || baseName == "apt-get" {
			mutation := !(len(base) == 2 && (base[1] == "--version" || base[1] == "-v" || base[1] == "--help" || base[1] == "-h"))
			c.packageOperation = c.packageOperation || mutation
			c.isolate = c.isolate || mutation
		}
		return true
	case *syntax.BinaryCmd:
		if command.Op != syntax.AndStmt && command.Op != syntax.OrStmt && command.Op != syntax.Pipe {
			return false
		}
		return c.statement(command.X, depth+1) && c.statement(command.Y, depth+1)
	case *syntax.Subshell:
		return c.statements(command.Stmts, depth+1)
	case *syntax.Block:
		return c.statements(command.Stmts, depth+1)
	default:
		// Functions, eval/source, loops and dynamic interpreter bodies cannot
		// obtain an automatic approval by hiding behind a simple first command.
		return false
	}
}

func reviewableProbeCall(name string, args []string) bool {
	if shellDatabaseVersionProbe(name, args) || shellFileMetadataProbe(name, args) {
		return true
	}
	switch name {
	case "command":
		if len(args) < 2 || args[0] != "-v" {
			return false
		}
		for _, name := range args[1:] {
			if !shellUnitName(name) || strings.ContainsAny(name, "/:") {
				return false
			}
		}
		return true
	case "hostname":
		return len(args) == 0
	case "ps":
		return len(args) == 4 && args[0] == "-p" && shellNonnegativeNumber(args[1]) && args[1] != "0" && args[2] == "-o" && (args[3] == "pid=,comm=" || args[3] == "comm=")
	case "head", "tail":
		if len(args) == 1 && strings.HasPrefix(args[0], "-n") {
			return shellNonnegativeNumber(strings.TrimPrefix(args[0], "-n"))
		}
		if len(args) == 1 && strings.HasPrefix(args[0], "-") {
			return shellNonnegativeNumber(strings.TrimPrefix(args[0], "-"))
		}
		return len(args) == 0 || len(args) == 2 && args[0] == "-n" && shellNonnegativeNumber(args[1])
	case "sort":
		return probeShortFlags(args, "unrfhb")
	case "ss":
		return probeShortFlags(args, "lntuap46H")
	case "free":
		return probeShortFlags(args, "bkmghtwl")
	case "df":
		for _, arg := range args {
			if strings.HasPrefix(arg, "-") && !probeShortFlags([]string{arg}, "hHkPTila") {
				return false
			}
		}
		return true
	case "dpkg":
		if len(args) == 0 || args[0] != "-l" && args[0] != "--list" {
			return false
		}
		for _, pattern := range args[1:] {
			if pattern == "" || strings.HasPrefix(pattern, "-") || strings.ContainsAny(pattern, "/\\") {
				return false
			}
		}
		return true
	case "dpkg-query":
		return reviewablePackageQuery(args)
	case "ip":
		for len(args) > 0 && (args[0] == "-4" || args[0] == "-6" || args[0] == "-o" || args[0] == "-br") {
			args = args[1:]
		}
		if len(args) == 1 && args[0] == "route" {
			return true
		}
		if len(args) < 2 || args[1] != "show" && args[1] != "list" {
			return false
		}
		switch args[0] {
		case "addr", "address":
			return len(args) == 2 || len(args) == 4 && args[2] == "scope" && (args[3] == "global" || args[3] == "link" || args[3] == "host")
		case "route":
			return len(args) == 2 || len(args) == 3 && args[2] == "default"
		}
	}
	return false
}

func reviewablePackageQuery(args []string) bool {
	action := ""
	formatted := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch arg {
		case "-W", "--show", "-l", "--list", "-s", "--status":
			if action != "" {
				return false
			}
			action = arg
		case "-f", "--showformat":
			index++
			if formatted || index >= len(args) {
				return false
			}
			formatted = true
		case "--no-pager":
		default:
			if strings.HasPrefix(arg, "-f") || strings.HasPrefix(arg, "--showformat=") {
				if formatted {
					return false
				}
				formatted = true
			} else if arg == "" || strings.HasPrefix(arg, "-") || strings.ContainsAny(arg, "/\\") {
				return false
			}
		}
	}
	return action != "" && (!formatted || action == "-W" || action == "--show")
}

func probeShortFlags(args []string, allowed string) bool {
	for _, arg := range args {
		if len(arg) < 2 || arg[0] != '-' || strings.Trim(arg[1:], allowed) != "" {
			return false
		}
	}
	return true
}

func (c *shellReviewCheck) word(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	start, end := int(word.Pos().Offset()), int(word.End().Offset())
	if start < 0 || end > len(c.source) || start >= end {
		return "", false
	}
	args, ok := literalCommand(c.source[start:end])
	if !ok || len(args) != 1 {
		return "", false
	}
	return args[0], true
}

func (c *shellReviewCheck) literalHeredoc(redirect *syntax.Redirect) bool {
	if redirect.Word == nil || redirect.Hdoc == nil {
		return false
	}
	start, end := int(redirect.Word.Pos().Offset()), int(redirect.Word.End().Offset())
	if start < 0 || start >= end || end > len(c.source) {
		return false
	}
	quoted := c.source[start:end]
	// A fully quoted delimiter disables every expansion in the data body.
	return len(quoted) >= 2 && (quoted[0] == '\'' && quoted[len(quoted)-1] == '\'' || quoted[0] == '"' && quoted[len(quoted)-1] == '"')
}

func reviewableShellEnvironment(name, value string) bool {
	switch name {
	case "DEBIAN_FRONTEND":
		return value == "noninteractive"
	case "LANG", "LC_ALL":
		return value == "C" || value == "C.UTF-8" || value == "en_US.UTF-8"
	default:
		return false
	}
}

func reviewableShellCall(args []string, cwd string) bool {
	name, trusted := trustedShellName(args[0])
	if !trusted {
		return false
	}
	if name == "env" {
		index := 1
		for index < len(args) {
			key, value, assignment := strings.Cut(args[index], "=")
			if !assignment {
				break
			}
			if !reviewableShellEnvironment(key, value) {
				return false
			}
			index++
		}
		if index <= 1 || index >= len(args) {
			return false
		}
		nested, _ := trustedShellName(args[index])
		return nested != "env" && reviewableShellCall(args[index:], cwd)
	}
	if name == "apt-get" || name == "apt" {
		return reviewablePackageArguments(args[1:])
	}
	// These plans depend on compileShellPlan's remote physical-path checks or
	// pager isolation. Keeping a composed original script would lose that guard.
	var quoted strings.Builder
	for _, arg := range args {
		quoted.WriteString(quoteShell(arg))
		quoted.WriteByte(' ')
	}
	if _, ok := planShellCommand(quoted.String()); ok {
		return false
	}
	if risk := literalShellRisk(ApproveForMe, quoted.String(), cwd, false); risk.Code == "approval_required" && !risk.Mandatory && !risk.Denied {
		return true
	}
	switch name {
	case "true", "false", "cat":
		return len(args) == 1
	case "sleep":
		if len(args) != 2 || strings.Trim(args[1], "0123456789.") != "" {
			return false
		}
		seconds, err := strconv.ParseFloat(args[1], 64)
		return err == nil && seconds >= 0
	case "wc":
		for _, arg := range args[1:] {
			if !strings.HasPrefix(arg, "-") || len(arg) < 2 || strings.Trim(arg[1:], "lwcmL") != "" {
				return false
			}
		}
		return true
	case "grep":
		values := append(append([]string{}, args[1:]...), "/_opscairn_stdin")
		plan, ok := planGrep(values)
		return ok && len(plan.Paths) == 1 && plan.Paths[0] == "/_opscairn_stdin"
	default:
		return false
	}
}

func reviewablePackageArguments(args []string) bool {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-v" || args[0] == "--help" || args[0] == "-h") {
		return true
	}
	operation, packages := "", 0
	for _, arg := range args {
		switch arg {
		case "-y", "--yes", "--assume-yes", "-q", "-qq", "--quiet", "-d", "--download-only", "--no-install-recommends",
			"-s", "--simulate", "--just-print", "--dry-run", "--recon", "--no-act":
			continue
		}
		if operation == "" {
			if arg != "install" && arg != "update" {
				return false
			}
			operation = arg
			continue
		}
		if operation != "install" || !reviewablePackageName(arg) {
			return false
		}
		packages++
	}
	return operation == "update" || operation == "install" && packages > 0
}

func reviewablePackageName(value string) bool {
	name, version, pinned := strings.Cut(value, "=")
	if name == "" || name[0] < 'a' || name[0] > 'z' || strings.HasSuffix(name, ".deb") ||
		strings.HasSuffix(name, "-") || strings.HasSuffix(name, "+") {
		return false
	}
	packageName, architecture, qualified := strings.Cut(name, ":")
	if strings.HasSuffix(packageName, "-") || strings.HasSuffix(packageName, "+") ||
		qualified && (architecture == "" || strings.Contains(architecture, ":")) {
		return false
	}
	for _, char := range name {
		if !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || strings.ContainsRune("+.-:", char)) {
			return false
		}
	}
	if pinned {
		if version == "" {
			return false
		}
		for _, char := range version {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("+.-:~", char)) {
				return false
			}
		}
	}
	return true
}
