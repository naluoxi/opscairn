package operation

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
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
	_, changed := redactExecutionData(encoded)
	return changed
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

// This is a best-effort output boundary, not a detector for arbitrary secrets.
// It runs before preview truncation so a truncated PEM cannot escape matching.
// The original execution fact remains encrypted in the operation ledger.
func redactExecutionData(raw []byte) ([]byte, bool) {
	var data any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&data) != nil {
		return []byte(`{"error":"执行结果无法安全解析"}`), true
	}
	changed := false
	var redact func(any) any
	redact = func(value any) any {
		switch item := value.(type) {
		case map[string]any:
			// This internal envelope is never model, history or progress data,
			// including when byte slices have been encoded as innocuous base64.
			if _, present := item["private_credential"]; present {
				delete(item, "private_credential")
				changed = true
			}
			// Tabular SQL results carry names and cell values separately.
			columns, _ := item["columns"].([]any)
			rows, _ := item["rows"].([]any)
			for index, column := range columns {
				name, _ := column.(string)
				if !secretExecutionField(name) && !dbworkspace.SensitiveResultColumn(name) {
					continue
				}
				for _, row := range rows {
					if cells, ok := row.([]any); ok && index < len(cells) && cells[index] != nil {
						cells[index], changed = redactedExecutionValue, true
					}
				}
			}
			for key, child := range item {
				if secretExecutionField(key) && child != nil {
					item[key], changed = redactedExecutionValue, true
				} else {
					item[key] = redact(child)
				}
			}
		case []any:
			for index, child := range item {
				item[index] = redact(child)
			}
		case string:
			for _, rule := range executionSecretPatterns {
				next := rule.pattern.ReplaceAllString(item, rule.replace)
				changed = changed || next != item
				item = next
			}
			return item
		}
		return value
	}
	data = redact(data)
	if changed {
		if object, ok := data.(map[string]any); ok {
			object["sensitive_output_redacted"] = true
		}
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return []byte(`{"error":"执行结果无法安全编码"}`), true
	}
	return encoded, changed
}
