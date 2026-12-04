package operation

import (
	"path"
	"strconv"
	"strings"
)

// A plan contains only literal operands and a bounded set of utility options.
// Paths retain their original spelling: cleaning symlink/.. before the remote
// physical-path check would change which object the user requested.
type shellCommandPlan struct {
	Name    string
	Action  string
	Options []string
	Pattern string
	Paths   []string
	Write   bool
	Delete  bool
}

func trustedShellName(executable string) (string, bool) {
	name := path.Base(executable)
	return name, !strings.Contains(executable, "/") || executable == "/bin/"+name || executable == "/usr/bin/"+name
}

func planShellCommand(command string) (shellCommandPlan, bool) {
	args, literal := literalCommand(command)
	if !literal {
		return shellCommandPlan{}, false
	}
	name, trusted := trustedShellName(args[0])
	if !trusted {
		return shellCommandPlan{}, false
	}
	plan := shellCommandPlan{Name: name}
	values := args[1:]
	if name == "systemctl" {
		return planSystemctl(values)
	}
	if name == "grep" {
		return planGrep(values)
	}
	if name == "sed" {
		return planSedRead(values)
	}
	short, long := "", map[string]string{}
	switch name {
	case "cat":
		short = "AbeEnstTuv"
		long = map[string]string{
			"--show-all": "-A", "--number-nonblank": "-b", "--show-ends": "-E",
			"--number": "-n", "--squeeze-blank": "-s", "--show-tabs": "-T",
			"--show-nonprinting": "-v", "--unbuffered": "-u",
		}
	case "touch":
		plan.Write = true
		short = "amc"
		long = map[string]string{"--no-create": "-c"}
	case "mkdir":
		plan.Write = true
		short = "p"
		long = map[string]string{"--parents": "-p"}
	case "rm":
		plan.Write, plan.Delete = true, true
		short = "rRf"
		long = map[string]string{"--recursive": "-r", "--force": "-f"}
	case "rmdir":
		plan.Write, plan.Delete = true, true
		// --parents would also remove ancestors outside the explicit targets.
		long = map[string]string{"--ignore-fail-on-non-empty": "--ignore-fail-on-non-empty"}
	default:
		return shellCommandPlan{}, false
	}
	options := true
	for _, value := range values {
		if options && value == "--" {
			options = false
			continue
		}
		if options && strings.HasPrefix(value, "-") && value != "-" {
			if normalized, ok := long[value]; ok {
				plan.Options = append(plan.Options, normalized)
				continue
			}
			if strings.HasPrefix(value, "--") || !appendShortOptions(&plan.Options, value[1:], short) {
				return shellCommandPlan{}, false
			}
			continue
		}
		options = false
		if value == "" || value == "-" || strings.HasPrefix(value, "-") {
			// Even after --, stdin and option-shaped paths are outside this subset.
			return shellCommandPlan{}, false
		}
		plan.Paths = append(plan.Paths, value)
	}
	limit := 6 // Remote reads pin descriptors 4 through 9 before exposing bytes.
	if plan.Write {
		limit = 16
	}
	return plan, len(plan.Paths) > 0 && len(plan.Paths) <= limit
}

func appendShortOptions(options *[]string, value, allowed string) bool {
	if value == "" {
		return false
	}
	for _, flag := range value {
		if !strings.ContainsRune(allowed, flag) {
			return false
		}
		*options = append(*options, "-"+string(flag))
	}
	return true
}

func planGrep(values []string) (shellCommandPlan, bool) {
	plan := shellCommandPlan{Name: "grep"}
	noValue := map[string]string{
		"--extended-regexp": "-E", "--fixed-strings": "-F", "--basic-regexp": "-G",
		"--ignore-case": "-i", "--invert-match": "-v", "--line-number": "-n",
		"--count": "-c", "--files-with-matches": "-l", "--files-without-match": "-L",
		"--no-filename": "-h", "--with-filename": "-H", "--only-matching": "-o",
		"--no-messages": "-s", "--quiet": "-q", "--silent": "-q",
		"--text": "-a", "--word-regexp": "-w", "--line-regexp": "-x",
	}
	withValue := map[string]string{
		"--max-count": "-m", "--after-context": "-A", "--before-context": "-B", "--context": "-C",
	}
	options, pattern := true, false
	for index := 0; index < len(values); index++ {
		value := values[index]
		if options && value == "--" {
			options = false
			continue
		}
		if options && strings.HasPrefix(value, "--") {
			if normalized, ok := noValue[value]; ok {
				plan.Options = append(plan.Options, normalized)
				continue
			}
			option, argument, hasValue := strings.Cut(value, "=")
			if option == "--regexp" {
				if !hasValue {
					index++
					if index >= len(values) {
						return shellCommandPlan{}, false
					}
					argument = values[index]
				}
				if pattern {
					return shellCommandPlan{}, false
				}
				plan.Pattern, pattern = argument, true
				continue
			}
			normalized, known := withValue[option]
			if !known {
				return shellCommandPlan{}, false
			}
			if !hasValue {
				index++
				if index >= len(values) {
					return shellCommandPlan{}, false
				}
				argument = values[index]
			}
			if !shellNonnegativeNumber(argument) {
				return shellCommandPlan{}, false
			}
			plan.Options = append(plan.Options, normalized, argument)
			continue
		}
		if options && strings.HasPrefix(value, "-") && value != "-" {
			flags := value[1:]
			for cursor := 0; cursor < len(flags); cursor++ {
				flag := flags[cursor]
				if strings.ContainsRune("EFGivnclLhHosqaIwx", rune(flag)) {
					plan.Options = append(plan.Options, "-"+string(flag))
					continue
				}
				if !strings.ContainsRune("emABC", rune(flag)) {
					return shellCommandPlan{}, false
				}
				argument := flags[cursor+1:]
				if argument == "" {
					index++
					if index >= len(values) {
						return shellCommandPlan{}, false
					}
					argument = values[index]
				}
				if flag == 'e' {
					if pattern {
						return shellCommandPlan{}, false
					}
					plan.Pattern, pattern = argument, true
				} else {
					if !shellNonnegativeNumber(argument) {
						return shellCommandPlan{}, false
					}
					plan.Options = append(plan.Options, "-"+string(flag), argument)
				}
				break
			}
			continue
		}
		options = false
		if !pattern {
			plan.Pattern, pattern = value, true
			continue
		}
		if value == "" || strings.HasPrefix(value, "-") {
			return shellCommandPlan{}, false
		}
		plan.Paths = append(plan.Paths, value)
	}
	return plan, pattern && len(plan.Paths) > 0 && len(plan.Paths) <= 6
}

func shellNonnegativeNumber(value string) bool {
	if value == "" || strings.Trim(value, "0123456789") != "" {
		return false
	}
	_, err := strconv.ParseUint(value, 10, 31)
	return err == nil
}

func planSystemctl(values []string) (shellCommandPlan, bool) {
	plan := shellCommandPlan{Name: "systemctl"}
	for index := 0; index < len(values); index++ {
		value := values[index]
		switch value {
		case "--no-pager", "--no-ask-password":
			// The dispatch guard enforces these for every accepted call.
		case "--full", "-l":
			plan.Options = append(plan.Options, "--full")
		case "--lines", "-n":
			index++
			if index >= len(values) || !shellNonnegativeNumber(values[index]) {
				return shellCommandPlan{}, false
			}
			plan.Options = append(plan.Options, "--lines="+values[index])
		default:
			if strings.HasPrefix(value, "--lines=") {
				if !shellNonnegativeNumber(strings.TrimPrefix(value, "--lines=")) {
					return shellCommandPlan{}, false
				}
				plan.Options = append(plan.Options, value)
			} else if plan.Action == "" {
				switch value {
				case "status", "is-active", "is-enabled", "is-system-running":
					plan.Action = value
				case "start", "stop", "restart", "reload":
					plan.Action, plan.Write = value, true
				default:
					return shellCommandPlan{}, false
				}
			} else if shellUnitName(value) {
				plan.Paths = append(plan.Paths, value)
			} else {
				return shellCommandPlan{}, false
			}
		}
	}
	if plan.Action == "" || plan.Action != "status" && len(plan.Options) > 0 {
		return shellCommandPlan{}, false
	}
	if plan.Action == "is-system-running" {
		return plan, len(plan.Paths) == 0
	}
	if plan.Write {
		return plan, len(plan.Paths) == 1
	}
	return plan, len(plan.Paths) > 0 && len(plan.Paths) <= 16 || plan.Action == "status" && len(plan.Paths) == 0
}

func planSedRead(values []string) (shellCommandPlan, bool) {
	if len(values) < 3 || values[0] != "-n" {
		return shellCommandPlan{}, false
	}
	script := values[1]
	if !strings.HasSuffix(script, "p") {
		return shellCommandPlan{}, false
	}
	numbers := strings.Split(strings.TrimSuffix(script, "p"), ",")
	if len(numbers) < 1 || len(numbers) > 2 {
		return shellCommandPlan{}, false
	}
	for _, number := range numbers {
		if !shellNonnegativeNumber(number) || strings.Trim(number, "0") == "" {
			return shellCommandPlan{}, false
		}
	}
	files := values[2:]
	if len(files) > 0 && files[0] == "--" {
		files = files[1:]
	}
	if len(files) == 0 || len(files) > 6 {
		return shellCommandPlan{}, false
	}
	for _, filename := range files {
		if filename == "" || strings.HasPrefix(filename, "-") {
			return shellCommandPlan{}, false
		}
	}
	return shellCommandPlan{Name: "sed", Pattern: script, Paths: files}, true
}

func shellUnitName(value string) bool {
	if value == "" || strings.HasPrefix(value, "-") {
		return false
	}
	for _, c := range value {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.@:-", c) {
			continue
		}
		return false
	}
	return true
}
