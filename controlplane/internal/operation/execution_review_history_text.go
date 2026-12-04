package operation

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Only historical user prose may be projected. The exact request, current
// user input, tool arguments and ledger are never rewritten.
const redactedHistorySource = "authenticated_user_redacted"

var historyAssignment = regexp.MustCompile(`(\b[A-Za-z_][A-Za-z0-9_-]*|密码|口令|令牌|密钥|认证凭据)[ \t]*[=：:][ \t]*`)

func reviewHistoryText(text string) (safe string, withheld bool) {
	projected, _, ok := projectHistoryAssignments(text, false)
	if !ok {
		return "", true
	}
	return projected, false
}

// Keep the original spelling, punctuation and quotes in the transmitted copy.
// The inspection copy substitutes a neutral label for each complete assignment:
// the general output filter intentionally treats even "PASSWORD=... rest of
// line" as sensitive. Every other byte still goes through the original checks.
// For an already projected message, only exact, bounded markers are accepted.
func projectHistoryAssignments(text string, verifyMarkers bool) (string, string, bool) {
	if !utf8.ValidString(text) || len(text) > 32*1024 || reviewURLCredentials.MatchString(text) || strings.Contains(text, "-----BEGIN ") {
		return "", "", false
	}
	var sent, inspect strings.Builder
	var values []string
	last := 0
	for _, match := range historyAssignment.FindAllStringSubmatchIndex(text, -1) {
		start, valueStart := match[0], match[1]
		if start < last {
			continue
		}
		key := text[match[2]:match[3]]
		switch strings.ToLower(key) {
		case "credential", "认证凭据":
			if !verifyMarkers {
				return "", "", false
			}
		case "authorization", "cookie", "private_key", "密钥":
			// Headers, keys and credential envelopes can contain multiple values.
			return "", "", false
		case "密码", "口令", "令牌":
		default:
			if !secretExecutionField(key) {
				continue
			}
		}
		value, end, next, ok := historyAssignmentValue(text, valueStart)
		if !ok || verifyMarkers && text[value:end] != redactedExecutionValue {
			return "", "", false
		}
		// In prose, a colon may introduce an instruction about a credential.
		// A quoted value or a verifier-generated marker has an explicit span.
		separator := strings.TrimSpace(text[match[3]:valueStart])
		if separator != "=" && value == valueStart && text[value:end] != redactedExecutionValue {
			return "", "", false
		}
		if text[value:end] != redactedExecutionValue {
			values = append(values, text[value:end])
		}
		sent.WriteString(text[last:value])
		sent.WriteString(redactedExecutionValue)
		sent.WriteString(text[end:next])
		inspect.WriteString(text[last:start])
		inspect.WriteString("(credential redacted)")
		last = next
	}
	if verifyMarkers && last == 0 {
		return "", "", false
	}
	sent.WriteString(text[last:])
	inspect.WriteString(text[last:])
	projected, remainder := sent.String(), inspect.String()
	for _, value := range values {
		if !strings.Contains(projected, value) {
			continue
		}
		// In a public format example, the supplied value can itself be a
		// credential field name. Also replace that noun in surrounding prose.
		// Arbitrary repeated values cannot safely be interpreted this way.
		var noun string
		switch value {
		case "密码", "口令", "令牌", "密钥":
			noun = "认证凭据"
		case "password", "passwd", "token":
			noun = "credential"
		default:
			return "", "", false
		}
		var ok bool
		projected, ok = replaceHistoryNoun(projected, value, noun)
		if !ok {
			return "", "", false
		}
		remainder, ok = replaceHistoryNoun(remainder, value, noun)
		if !ok {
			return "", "", false
		}
	}
	if reviewPlainTextSecret(remainder) || reviewMaterialSecret(remainder, 0, "", "") {
		return "", "", false
	}
	return projected, remainder, true
}

// Leave resource paths, identifiers and quoted literals to manual review.
// Rewriting an embedded label there could change the scope of a restriction.
func replaceHistoryNoun(text, original, replacement string) (string, bool) {
	var out strings.Builder
	for {
		start := strings.Index(text, original)
		if start < 0 {
			out.WriteString(text)
			return out.String(), true
		}
		end := start + len(original)
		prev, _ := utf8.DecodeLastRuneInString(text[:start])
		next, _ := utf8.DecodeRuneInString(text[end:])
		for _, r := range []rune{prev, next} {
			if r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("/\\_-@'\"`", r)) {
				return "", false
			}
		}
		if next == '.' && end+1 < len(text) && !unicode.IsSpace(rune(text[end+1])) {
			return "", false
		}
		out.WriteString(text[:start])
		out.WriteString(replacement)
		// Preserve the parseable key on an already masked assignment. A noun in
		// ordinary prose might name a resource, so mark its replacement visibly.
		if !historyMaskedAssignment(text[end:]) {
			out.WriteString(redactedExecutionValue)
		}
		text = text[end:]
	}
}

func historyMaskedAssignment(tail string) bool {
	tail = strings.TrimLeft(tail, " \t")
	separator, n := utf8.DecodeRuneInString(tail)
	if separator != '=' && separator != ':' && separator != '：' {
		return false
	}
	tail = strings.TrimLeft(tail[n:], " \t")
	start, end, _, ok := historyAssignmentValue(tail, 0)
	return ok && tail[start:end] == redactedExecutionValue
}

// Return the exact value span and the end of the assignment including a
// closing quote. Ambiguous quoting, escapes and compound expressions retain
// the manual-review fallback instead of exposing a possible value suffix.
func historyAssignmentValue(text string, start int) (value, end, next int, ok bool) {
	if start >= len(text) {
		return
	}
	first, n := utf8.DecodeRuneInString(text[start:])
	closing := rune(0)
	switch first {
	case '"', '\'':
		closing = first
	case '“':
		closing = '”'
	case '‘':
		closing = '’'
	}
	if closing != 0 {
		value = start + n
		for i, r := range text[value:] {
			switch r {
			case '\\', '\n', '\r':
				return
			}
			if r == closing {
				end = value + i
				next = end + utf8.RuneLen(r)
				ok = end > value && historyValueBoundary(text, next)
				return
			}
		}
		return
	}
	if strings.HasPrefix(text[start:], redactedExecutionValue) {
		end = start + len(redactedExecutionValue)
		return start, end, end, historyBareBoundary(text, end)
	}
	for i, r := range text[start:] {
		at := start + i
		if historyValueBoundary(text, at) {
			return start, at, at, at > start && historyBareBoundary(text, at)
		}
		if !(unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune("_-@.+!%#:/=", r)) {
			return
		}
	}
	return start, len(text), len(text), true
}

// A horizontal space alone cannot separate a free-form unquoted password
// from its next word. Require an end, sentence separator, or line break.
func historyBareBoundary(text string, at int) bool {
	for at < len(text) {
		r, n := utf8.DecodeRuneInString(text[at:])
		if r == '\r' || r == '\n' || !unicode.IsSpace(r) {
			break
		}
		at += n
	}
	return historyValueBoundary(text, at)
}

func historyValueBoundary(text string, at int) bool {
	if at == len(text) {
		return true
	}
	r, n := utf8.DecodeRuneInString(text[at:])
	if unicode.IsSpace(r) || r == ';' {
		return true
	}
	if strings.ContainsRune("。！？；，、", r) {
		if at+n == len(text) {
			return true
		}
		after, _ := utf8.DecodeRuneInString(text[at+n:])
		return unicode.IsSpace(after) || unicode.Is(unicode.Han, after)
	}
	if r == ',' || r == '.' {
		after, _ := utf8.DecodeRuneInString(text[at+n:])
		return at+n == len(text) || unicode.IsSpace(after)
	}
	return false
}
