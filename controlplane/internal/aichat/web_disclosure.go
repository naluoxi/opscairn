package aichat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Only static categories and guidance may cross the tool boundary. Keep
// configured targets and conversation matches indistinguishable.
type webRejection struct {
	category, message string
}

func (e *webRejection) Error() string { return errWebRejected.Error() }
func (e *webRejection) Unwrap() error { return errWebRejected }

var (
	errWebLocalPath  = &webRejection{"local_path", "搜索内容疑似包含本地文件路径，请仅提供公开查询或公开网页地址"}
	errWebAddress    = &webRejection{"non_public_address", "请移除非公开地址或个人联系方式，仅使用公开域名"}
	errWebCredential = &webRejection{"credential", "内容疑似包含凭据或签名参数，请勿向 Tavily 发送此类信息"}
	errWebContext    = &webRejection{"protected_context", "内容可能涉及受保护的资产或会话信息，请仅使用公开资料"}
	errWebSite       = &webRejection{"invalid_site", "请在 site: 后紧跟公开域名和可选的网页路径"}
)

var (
	webValueToken = regexp.MustCompile(`[\pL\pN_.-]+`)
	webEscapes    = regexp.MustCompile(`(?:%[0-9a-fA-F]{2}|\+)+`)
)

// Search text can contain literal percent signs alongside encoded URLs.
// A single literal percent must not disable decoding in the rest of the query.
func decodeWebText(text string) string {
	if !strings.ContainsAny(text, "%+") {
		return text
	}
	return webEscapes.ReplaceAllStringFunc(text, func(escapes string) string {
		decoded, _ := url.QueryUnescape(escapes)
		return decoded
	})
}

// Match only the proposed outbound data. Managed destinations are protected
// before consulting the caller's conversation or grant-specific history.
func (s *Service) checkWebDisclosure(ctx context.Context, argument string, history func(string) error) error {
	text := disclosureText(argument)
	if decoded := decodeWebText(argument); decoded != argument {
		if webSecrets.MatchString(decoded) {
			return errWebCredential
		}
		text += "\n" + disclosureText(decoded)
	}
	// Check configured target addresses even if the model has not listed assets.
	// Match full address tokens, so an incidental word cannot match part of a host.
	var addresses []string
	for _, token := range webValueToken.FindAllString(text, -1) {
		if value := strings.Trim(token, "."); value != "" {
			addresses = append(addresses, value)
		}
	}
	slices.Sort(addresses)
	addresses = slices.Compact(addresses)
	var privateAddress bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM hosts WHERE lower(rtrim(address, '.'))=ANY($1) OR (name LIKE '%.%' AND lower(rtrim(name, '.'))=ANY($1))
		UNION ALL SELECT 1 FROM ssh_connections WHERE lower(rtrim(address, '.'))=ANY($1)
		UNION ALL SELECT 1 FROM database_connections WHERE lower(rtrim(address, '.'))=ANY($1)
		UNION ALL SELECT 1 FROM rdp_desktops WHERE lower(rtrim(address, '.'))=ANY($1)
	)`, addresses).Scan(&privateAddress)
	if err != nil {
		return err
	}
	if privateAddress {
		return errWebContext
	}

	return history(text)
}

func (r *Run) checkConversationDisclosure(text string) error {
	rows, err := r.service.db.QueryContext(r.ctx, `WITH turns AS (
		SELECT id,workspace_references FROM ai_turns WHERE conversation_id=$1
	)
	SELECT 0::bigint, workspace_references, NULL::bytea FROM turns WHERE workspace_references<>'[]'::jsonb
	UNION ALL SELECT 0::bigint,m.workspace_references,NULL::bytea FROM ai_user_messages m JOIN turns t ON t.id=m.applied_turn_id
		WHERE m.status='included' AND m.workspace_references<>'[]'::jsonb
	UNION ALL SELECT c.id,c.resource_refs,c.encrypted_result FROM ai_tool_calls c JOIN turns t ON t.id=c.turn_id
		WHERE c.resource_refs<>'[]'::jsonb AND octet_length(c.encrypted_result)>0`, r.conversation)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var toolID idgen.ID
		var refs, sealed []byte
		if err := rows.Scan(&toolID, &refs, &sealed); err != nil {
			return err
		}
		if matchesDisclosureJSON(text, refs) {
			return errWebContext
		}
		if toolID == 0 {
			continue
		}
		raw, err := r.service.vault.Open(fmt.Sprintf("ai-tool-result:%d", toolID), sealed)
		if err != nil {
			return err
		}
		matching := matchesDisclosureJSON(text, raw)
		clear(raw)
		if matching {
			return errWebContext
		}
	}
	return rows.Err()
}

func disclosureText(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func containsDisclosureValue(text, value string) bool {
	if value == "" {
		return false
	}
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' }
	for {
		index := strings.Index(text, value)
		if index < 0 {
			return false
		}
		left, _ := utf8.DecodeLastRuneInString(text[:index])
		end := index + len(value)
		right, _ := utf8.DecodeRuneInString(text[end:])
		// An absolute path can immediately follow the host in a URL or site filter.
		if (!word(left) || strings.HasPrefix(value, "/")) && !word(right) {
			return true
		}
		text = text[end:]
	}
}

func matchesDisclosureJSON(text string, raw []byte) bool {
	return visitDisclosureJSON(raw, func(_ string, value string) bool { return containsDisclosureValue(text, value) })
}

// MergeWebContext retains only the terms used by the disclosure matcher.
// Repeated status checks should not copy entire tool responses into storage.
func MergeWebContext(messages ...json.RawMessage) (json.RawMessage, error) {
	values := map[string][]string{}
	seen := map[string]bool{}
	for _, raw := range messages {
		if len(raw) == 0 {
			continue
		}
		if !json.Valid(raw) {
			return nil, aitools.ErrInvalid
		}
		visitDisclosureJSON(raw, func(key, value string) bool {
			if !seen[value] && value != "" {
				seen[value] = true
				values[key] = append(values[key], value)
			}
			return false
		})
	}
	for key := range values {
		slices.Sort(values[key])
	}
	return json.Marshal(values)
}

// The same rules project a new result and check an earlier projection. The
// visitor may stop early on a match. Never include field names in errors.
func visitDisclosureJSON(raw []byte, visit func(string, string) bool) bool {
	var root any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&root) != nil {
		return false
	}
	var matches func(string, any) bool
	matches = func(key string, node any) bool {
		switch value := node.(type) {
		case map[string]any:
			for field, item := range value {
				if matches(field, item) {
					return true
				}
			}
		case []any:
			for _, item := range value {
				if matches(key, item) {
					return true
				}
			}
		case string:
			return visitDisclosureField(key, value, visit)
		case json.Number:
			return visitDisclosureField(key, string(value), visit)
		}
		return false
	}
	return matches("", root)
}

func visitDisclosureField(key, value string, visit func(string, string) bool) bool {
	switch key {
	case "path", "cwd":
		path := disclosureText(value)
		// The filesystem root carries no asset detail and occurs in URL schemes.
		return path != "/" && visit(key, path)
	case "address", "database_name", "password", "token", "secret", "api_key", "private_key":
		return visit(key, disclosureText(value))
	case "id", "host_id", "database_id", "connection_id", "memory_id", "session_id", "execution_id", "related_host_ids":
		// Resource IDs are long decimal strings. Avoid matching ordinary numbers.
		return len(value) >= 12 && visit(key, value)
	case "name", "hostname", "host_name", "connection_name", "database":
		name := disclosureText(value)
		// Bare product names are ambiguous, even if used as an asset label.
		return strings.ContainsAny(name, " -_.") && visit(key, name)
	case "body", "summary", "content", "text", "stdout", "stderr", "output", "description":
		for _, line := range strings.Split(value, "\n") {
			line = disclosureText(line)
			if utf8.RuneCountInString(line) >= 12 && visit(key, line) {
				return true
			}
		}
	}
	return false
}
