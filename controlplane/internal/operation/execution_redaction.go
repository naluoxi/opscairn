package operation

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

const redactedExecutionValue = "[REDACTED]"

var executionSecretPatterns = []struct {
	pattern *regexp.Regexp
	replace string
}{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`), redactedExecutionValue},
	{regexp.MustCompile(`(?im)^((?:export\s+)?[A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_KEY|PRIVATE_KEY)\s*=\s*).+$`), `${1}` + redactedExecutionValue},
	{regexp.MustCompile(`(?i)("(?:password|passwd|secret|token|api_key|private_key|credential|access_token|refresh_token)"\s*:\s*)"(?:\\.|[^"\\])*"`), `${1}"` + redactedExecutionValue + `"`},
	{regexp.MustCompile(`(?i)(authorization:\s*(?:bearer|basic)\s+)\S+`), `${1}` + redactedExecutionValue},
	{regexp.MustCompile(`(?i)(\bPASSWORD\s+)'(?:''|[^'])*'`), `${1}'` + redactedExecutionValue + `'`},
	{regexp.MustCompile(`(?i)(\b(?:PW|MYSQL_PWD|PGPASSWORD|AWS_SECRET_ACCESS_KEY|[A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_KEY|PRIVATE_KEY))\s*=\s*)(?:"(?:\\.|[^"\\])*"|'(?:[^']*)'|[^\s;]+)`), `${1}` + redactedExecutionValue},
	{regexp.MustCompile(`(?i)(--password(?:=|\s+))(?:"(?:\\.|[^"\\])*"|'[^']*'|[^\s;]+)`), `${1}` + redactedExecutionValue},
	{regexp.MustCompile(`(?i)(\b(?:mysql|mariadb|mysqldump|mariadb-dump)\b[^\n;]*?\s-p)([^\s;]+)`), `${1}` + redactedExecutionValue},
	{regexp.MustCompile(`(://[^/\s:@]+:)[^@\s]+@`), `${1}` + redactedExecutionValue + `@`},
}

// Used only for preflight inspection and unversioned ledger replay.
func redactExecutionText(text string) string {
	for _, rule := range executionSecretPatterns {
		text = rule.pattern.ReplaceAllString(text, rule.replace)
	}
	return text
}

func requiresSecretChannel(action string, request ExecutionRequest) bool {
	switch action {
	case "execute_shell":
		// Ordinary commands and their intent go through the selected approval mode.
		if !request.PrivateOutput {
			return false
		}
		if !privateShellTemplateSafe(request.Command) {
			return true
		}
		request.Command = ""
	case "execute_sql", "query_sql":
		// Check SQL using the dialect of the authorized connection later.
		request.SQL, request.Description, request.Reason = "", "", ""
	}
	return executionContainsSecret(request)
}

func executionContainsSecret(request ExecutionRequest) bool {
	request.Command = shellCredentialMaterial(request.Command, false)
	if request.SQL != "" {
		if secret, _ := reviewSQLSecret(request.SQL); secret {
			return true
		}
	}
	encoded, err := json.Marshal(request)
	if err != nil || reviewURLCredentials.Match(encoded) {
		return true
	}
	return inspectionContainsSecret(encoded)
}

// A validated SQL statement can appear verbatim in the human-readable
// confirmation text. Inspect its syntax once and inspect all surrounding text
// for credentials. Only inspection copies use the placeholder.
func executionSQLContainsSecret(engine string, request ExecutionRequest) bool {
	switch engine {
	case "", "postgres", "mysql", "mariadb":
		secret, parsed := reviewSQLSecretForEngine(engine, request.SQL)
		if secret {
			return true
		}
		if parsed {
			request.Reason = strings.ReplaceAll(request.Reason, request.SQL, "[SQL]")
			request.Description = strings.ReplaceAll(request.Description, request.SQL, "[SQL]")
			request.SQL = ""
		}
	}
	return executionContainsSecret(request)
}

func secretExecutionField(name string) bool {
	name = strings.ToLower(strings.ReplaceAll(name, "-", "_"))
	switch name {
	case "password", "passwd", "pw", "rolpassword", "mysql_pwd", "pgpassword", "aws_secret_access_key", "secret", "token", "api_key", "private_key", "credential", "authorization", "cookie", "access_token", "refresh_token":
		return true
	}
	for _, suffix := range []string{"_password", "_passwd", "_secret", "_token", "_api_key", "_private_key"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func inspectionContainsSecret(raw []byte) bool {
	var data any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&data) != nil {
		return true
	}
	_, changed := maskLegacyValue(data)
	return changed
}

// Only use on a disposable inspection copy or an old Shell/file receipt.
// New tool output never passes through these heuristics.
func maskLegacyValue(value any) (any, bool) {
	changed := false
	switch item := value.(type) {
	case map[string]any:
		for key, child := range item {
			if key == "private_credential" {
				delete(item, key)
				changed = true
			} else if child != nil && secretExecutionField(key) {
				item[key], changed = redactedExecutionValue, true
			} else if masked, ok := maskLegacyValue(child); ok {
				item[key], changed = masked, true
			}
		}
	case []any:
		for i, child := range item {
			if masked, ok := maskLegacyValue(child); ok {
				item[i], changed = masked, true
			}
		}
	case string:
		masked := redactExecutionText(item)
		return masked, masked != item
	}
	return value, changed
}
