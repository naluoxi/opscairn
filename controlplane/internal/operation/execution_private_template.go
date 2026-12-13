package operation

import (
	"regexp"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

var privateSecretAssignment = regexp.MustCompile(`(?i)\b(?:PW|MYSQL_PWD|PGPASSWORD|AWS_SECRET_ACCESS_KEY|[A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_KEY|PRIVATE_KEY))\s*=\s*(?:"(?:\\.|[^"\\])*"|'[^']*'|[^\s;]+)`)
var privateSQLCredential = regexp.MustCompile(`(?i)\b(?:IDENTIFIED\s+BY|PASSWORD)\s+(?:'([^']*)'|"([^"]*)")`)
var privatePasswordOption = regexp.MustCompile(`(?i)--password(?:=|\s+)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s;]+)`)
var privateVariableReference = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\})$`)
var privateFormatParameter = regexp.MustCompile(`(?i)\b(?:PW|MYSQL_PWD|PGPASSWORD|AWS_SECRET_ACCESS_KEY|[A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_KEY|PRIVATE_KEY))\s*=\s*%s(\\[nrt]|[\t \r\n]|$)`)
var privateJSONPasswordFormat = regexp.MustCompile(`(?i)([{,]\s*)"password"\s*:\s*"%s"(\s*[,}])`)
var privateFormatPromptEnd = regexp.MustCompile(`([ \t]-p)(\\n)?$`)

func privateRuntimeSecret(value string) bool {
	value = strings.Trim(strings.TrimSpace(value), `"'`)
	// A variable expression contains no resolved credential bytes. A public
	// script may derive another variable from the supplied runtime value; this
	// lexical material check does not prove the variable's source or effects.
	return privateVariableReference.MatchString(value)
}

// In a literal file search, distinguish find's output action from a database
// client's attached password. Consume predicate operands so text passed to a
// predicate or embedded command can never qualify as the action.
func findPrintfOption(command string, words []*syntax.Word) *syntax.Word {
	expression := false
	for i := 0; i < len(words); i++ {
		word, literal := shellSourceWord(command, words[i])
		if !literal {
			return nil
		}
		if !expression && (strings.HasPrefix(word, "/") || word == "." || strings.HasPrefix(word, "./")) {
			continue
		}
		expression = true
		switch word {
		case "-name", "-iname", "-path", "-ipath", "-type", "-maxdepth", "-mindepth":
			i++
			if i >= len(words) {
				return nil
			}
			if _, literal := shellSourceWord(command, words[i]); !literal {
				return nil
			}
		case "(", ")", "!", "-a", "-o", "-xdev":
		case "-printf":
			if i == len(words)-2 {
				if _, literal := shellSourceWord(command, words[i+1]); literal {
					return words[i]
				}
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// Only the material-check copy changes. Ordinary command data, including
// find's format argument, comments, and other commands, is still inspected.
// For private output also recognize printf placeholders fed by runtime values.
func shellCredentialMaterial(command string, private bool) string {
	if !private && !strings.Contains(command, "-printf") {
		return command
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return command
	}
	type replacement struct {
		start, end int
		value      string
	}
	var replacements []replacement
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		executable, literal := shellSourceWord(command, call.Args[0])
		name, trusted := trustedShellName(executable)
		if !literal || !trusted {
			return true
		}
		if name == "find" {
			if word := findPrintfOption(command, call.Args[1:]); word != nil {
				replacements = append(replacements, replacement{int(word.Pos().Offset()), int(word.End().Offset()), "FIND_FORMAT_OPTION"})
			}
			return true
		}
		if !private || name != "printf" {
			return true
		}
		formatIndex := 1
		format, literal := shellSourceWord(command, call.Args[formatIndex])
		if literal && format == "--" {
			formatIndex++
			if formatIndex >= len(call.Args) {
				return true
			}
			format, literal = shellSourceWord(command, call.Args[formatIndex])
		}
		if !literal {
			return true
		}
		for _, argument := range call.Args[formatIndex+1:] {
			start, end := int(argument.Pos().Offset()), int(argument.End().Offset())
			if !privateRuntimeSecret(command[start:end]) {
				return true
			}
		}
		// A login example ending in a bare -p has no attached password.
		// Separate the format's line ending and closing quote in the inspection
		// copy only. Literal values elsewhere in the command are still checked.
		normalized := privateFormatPromptEnd.ReplaceAllString(format, "${1} ${2}")
		if len(call.Args) > formatIndex+1 {
			normalized = privateFormatParameter.ReplaceAllString(normalized, "RUNTIME_PARAMETER${1}")
			normalized = privateJSONPasswordFormat.ReplaceAllString(normalized, `${1}"runtime_parameter":"%s"${2}`)
		}
		if normalized != format {
			word := call.Args[formatIndex]
			replacements = append(replacements, replacement{int(word.Pos().Offset()), int(word.End().Offset()), quoteShell(normalized)})
		}
		return true
	})
	sort.Slice(replacements, func(i, j int) bool { return replacements[i].start < replacements[j].start })
	var material strings.Builder
	start := 0
	for _, item := range replacements {
		material.WriteString(command[start:item.start])
		material.WriteString(item.value)
		start = item.end
	}
	material.WriteString(command[start:])
	return material.String()
}

// The private channel supplies the value after approval. These checks concern
// literal credential material, not the meaning of an application's arguments.
// They do not claim to detect arbitrary secrets hidden in program source.
func privateShellTemplateSafe(command string) bool {
	if strings.TrimSpace(command) == "" {
		return false
	}
	safe := true
	sanitized := privateSecretAssignment.ReplaceAllStringFunc(shellCredentialMaterial(command, true), func(match string) string {
		parts := strings.SplitN(match, "=", 2)
		if len(parts) == 2 && privateRuntimeSecret(parts[1]) {
			return "RUNTIME_PARAMETER"
		}
		safe = false
		return match
	})
	sanitized = privateSQLCredential.ReplaceAllStringFunc(sanitized, func(match string) string {
		groups := privateSQLCredential.FindStringSubmatch(match)
		value := groups[1]
		if groups[2] != "" {
			value = groups[2]
		}
		if privateRuntimeSecret(value) {
			return "RUNTIME_CREDENTIAL"
		}
		safe = false
		return match
	})
	sanitized = privatePasswordOption.ReplaceAllStringFunc(sanitized, func(match string) string {
		value := strings.TrimPrefix(strings.TrimPrefix(match, "--password="), "--password")
		if privateRuntimeSecret(value) {
			return "RUNTIME_PARAMETER"
		}
		safe = false
		return match
	})
	return safe && !privateTemplateContainsSecret(sanitized)
}
