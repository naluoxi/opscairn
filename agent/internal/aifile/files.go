// Package aifile provides bounded, snapshot-bound file primitives for approved
// structured operations. It does not grant authorization or check Agent UID;
// those checks belong to the authenticated execution manager and controller.
package aifile

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/proto/execution"
)

type fileError struct{ code string }

func (e *fileError) Error() string { return e.code }

func failure(code string) error { return &fileError{code: code} }

// Edit retains the synchronous compatibility entry point. Managed execution
// must use EditContext so a revoked or cancelled request cannot publish later.
func Edit(request execution.FileRequest) (*execution.FileSnapshot, error) {
	return EditContext(context.Background(), request)
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return failure("file_context_invalid")
	}
	if ctx.Err() != nil {
		return failure("file_cancelled")
	}
	return nil
}

// ErrorCode never forwards OS errors, file contents or private target details.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var detail *fileError
	if errors.As(err, &detail) {
		return detail.code
	}
	return "file_access_failed"
}

func validatePath(filename string) error {
	if filename == "" || len(filename) > execution.MaxFilePathBytes ||
		strings.ContainsRune(filename, 0) || !filepath.IsAbs(filename) ||
		filepath.Clean(filename) != filename || filepath.Base(filename) == string(filepath.Separator) {
		return failure("file_path_invalid")
	}
	if protectedPath(filename) {
		return failure("protected_path")
	}
	return nil
}

func protectedPath(filename string) bool {
	filename = strings.ToLower(filepath.ToSlash(filepath.Clean(filename)))
	for _, root := range []string{
		"/var/lib/opscairn", "/var/lib/opscairn-agent", "/proc", "/sys", "/dev",
		"/etc/shadow", "/etc/gshadow", "/etc/ssh", "/etc/ssl/private",
		"/private/var/lib/opscairn", "/private/var/lib/opscairn-agent",
		"/private/etc/shadow", "/private/etc/gshadow", "/private/etc/ssh", "/private/etc/ssl/private",
	} {
		if filename == root || strings.HasPrefix(filename, root+"/") {
			return true
		}
	}
	for _, prefix := range []string{"/var/lib/opscairn", "/private/var/lib/opscairn"} {
		if strings.HasPrefix(filename, prefix) {
			return true
		}
	}
	for _, root := range []string{"/etc/systemd/system", "/lib/systemd/system", "/usr/lib/systemd/system"} {
		for _, unit := range []string{"opscairn.service", "opscairn-agent.service"} {
			service := root + "/" + unit
			if filename == service || filename == service+".d" || strings.HasPrefix(filename, service+".d/") {
				return true
			}
		}
	}
	if agentRuntimePath(filename) {
		return true
	}
	for _, part := range strings.Split(filename, "/") {
		switch part {
		case ".ssh", ".aws", ".git", ".agents", ".codex", ".gnupg", ".kube":
			return true
		}
	}
	name := filepath.Base(filename)
	switch name {
	case ".env", ".netrc", ".pgpass", ".my.cnf", ".bash_history", ".zsh_history",
		"id_rsa", "id_ed25519", "id_ecdsa", "credentials", "credentials.json", "secrets":
		return true
	}
	return strings.HasPrefix(name, ".env.") || strings.HasPrefix(name, "secrets.") ||
		strings.HasSuffix(name, ".key") || strings.HasSuffix(name, ".p12") || strings.HasSuffix(name, ".pfx")
}

func agentRuntimePath(filename string) bool {
	executable, err := os.Executable()
	if err != nil {
		// The actual executable identity is required for platform self-protection.
		return true
	}
	state := filepath.Join(filepath.Dir(executable), "agent-state.json")
	defaultState := state
	if filename == strings.ToLower(filepath.ToSlash(executable)) {
		return true
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return true
	}
	if filename == strings.ToLower(filepath.ToSlash(executable)) {
		return true
	}
	for index, argument := range os.Args[1:] {
		if argument == "-state" || argument == "--state" {
			if index+2 < len(os.Args) {
				state = os.Args[index+2]
			}
			break
		}
		if value, found := strings.CutPrefix(argument, "-state="); found {
			state = value
			break
		}
		if value, found := strings.CutPrefix(argument, "--state="); found {
			state = value
			break
		}
	}
	if state == "" {
		state = defaultState
	}
	state, err = filepath.Abs(state)
	if err != nil {
		return true
	}
	base := strings.TrimSuffix(state, filepath.Ext(state))
	for _, target := range []string{state, base + "-client-cert.pem", base + "-client-key.pem", base + "-ca.pem"} {
		if filename == strings.ToLower(filepath.ToSlash(target)) {
			return true
		}
		if physical, err := filepath.EvalSymlinks(target); err == nil && filename == strings.ToLower(filepath.ToSlash(physical)) {
			return true
		}
	}
	return false
}

var secretAssignment = regexp.MustCompile(`(?im)^[\t ]*(?:export[\t ]+)?["']?([a-z_][a-z0-9_.-]*)["']?[\t ]*[:=][\t ]*([^\r\n]*)`)
var secretURL = regexp.MustCompile(`://[^/\s:@]+:[^@\s]+@`)
var privateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
var secretSQL = regexp.MustCompile(`(?i)\bIDENTIFIED\s+BY\s+['"][^'"]+['"]`)
var bearerToken = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`)

func validateContent(content string) error {
	if len(content) > execution.MaxFileBytes {
		return failure("file_size_limit")
	}
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return failure("file_encoding_unsupported")
	}
	if secretURL.MatchString(content) || privateKey.MatchString(content) || secretSQL.MatchString(content) || bearerToken.MatchString(content) {
		return failure("secret_channel_required")
	}
	var structured any
	if json.Unmarshal([]byte(content), &structured) == nil && secretJSON(structured) {
		return failure("secret_channel_required")
	}
	for _, match := range secretAssignment.FindAllStringSubmatch(content, -1) {
		value := strings.TrimSpace(match[2])
		if secretName(match[1]) && value != "" && value != `""` && value != `''` && !strings.HasPrefix(value, "#") && !strings.HasPrefix(value, ";") {
			return failure("secret_channel_required")
		}
	}
	return nil
}

func secretName(name string) bool {
	name = strings.NewReplacer("-", "_", ".", "_").Replace(strings.ToLower(name))
	for _, suffix := range []string{"password", "passwd", "passphrase", "_secret", "_token", "_private_key", "_api_key", "_secret_key", "_access_key", "_access_key_id"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	switch name {
	case "pw", "mysql_pwd", "secret", "token", "private_key", "api_key", "secret_key", "access_key", "access_key_id":
		return true
	}
	return false
}

func secretJSON(value any) bool {
	switch item := value.(type) {
	case map[string]any:
		for key, child := range item {
			if secretName(key) && child != nil && child != "" {
				return true
			}
			if secretJSON(child) {
				return true
			}
		}
	case []any:
		for _, child := range item {
			if secretJSON(child) {
				return true
			}
		}
	}
	return false
}
