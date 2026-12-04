package aichat

import (
	"encoding/json"
	"strings"
)

// A valid handoff separates decisions, exact values, observed progress and
// remaining work. Plain acknowledgements from earlier turns cannot replace history.
func decodeContextHandoff(output string) (string, error) {
	raw := strings.TrimSpace(output)
	if strings.HasPrefix(raw, "```") {
		fence, body, found := strings.Cut(raw, "\n")
		fence = strings.ToLower(strings.TrimSpace(fence))
		if !found || (fence != "```json" && fence != "```") {
			return "", ErrIncomplete
		}
		raw, found = strings.CutSuffix(body, "\n```")
		if !found {
			return "", ErrIncomplete
		}
	}
	if !json.Valid([]byte(raw)) {
		return "", ErrIncomplete
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	if token, _ := decoder.Token(); token != json.Delim('{') {
		return "", ErrIncomplete
	}
	sections := make(map[string][]string)
	for decoder.More() {
		token, _ := decoder.Token()
		key := token.(string)
		if _, duplicate := sections[key]; duplicate || len(sections) == 4 {
			return "", ErrIncomplete
		}
		var values []string
		if err := decoder.Decode(&values); err != nil || values == nil {
			return "", ErrIncomplete
		}
		sections[key] = values
	}

	var lines []string
	for _, section := range []struct{ key, heading string }{
		{"decisions", "Decisions"},
		{"exact_values", "Exact values"},
		{"progress", "Progress"},
		{"pending", "Pending"},
	} {
		values, ok := sections[section.key]
		if !ok {
			return "", ErrIncomplete
		}
		if len(values) > 0 {
			lines = append(lines, section.heading)
		}
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return "", ErrIncomplete
			}
			lines = append(lines, "- "+value)
		}
	}
	if len(lines) == 0 {
		return "", ErrIncomplete
	}
	return strings.Join(lines, "\n"), nil
}
