package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAgentSetupDocuments(t *testing.T) {
	f := newMCPFixture(t)
	const path = "/api/agent-setup/"
	const root = path + "skills/opscairn/"
	const start = path + "prompt.md"
	get := func(route string) string {
		t.Helper()
		w := f.send(t, "GET", route, "", "", 200)
		body := w.Body.String()
		if w.Header().Get("Content-Type") != "text/markdown; charset=utf-8" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
			w.Header().Get("Cache-Control") != "no-store" || strings.Contains(body, "{{") || strings.Contains(body, "fixture-a") {
			t.Fatalf("unexpected setup response for %s", route)
		}
		return body
	}
	prompt := get(start)
	if !strings.Contains(prompt, "~/.codex/skills/opscairn/") || !strings.Contains(prompt, "$CODEX_HOME/skills/opscairn/") ||
		strings.Contains(prompt, ".agents/skills/") {
		t.Fatal("Codex must install the skill in its own home directory")
	}
	for _, term := range []string{testResource, "Codex CLI", "Claude Code", "OpenCode", "Cursor", testIssuer + root + "SKILL.md"} {
		if !strings.Contains(prompt, term) {
			t.Fatalf("setup prompt missing %q", term)
		}
	}
	for _, prefix := range []string{"codex ", "codex -c features.secret_auth_storage=true "} {
		for _, command := range []string{"mcp list", "mcp add opscairn --url '" + testResource + "'", "mcp login opscairn"} {
			if !strings.Contains(prompt, prefix+command) {
				t.Errorf("missing setup command %s%s", prefix, command)
			}
		}
	}
	for _, term := range []string{"CODEX_APP_RUNTIME_CLI_PATH", "codex features list", "codex -c features.secret_auth_storage=true app-server", "mcpServerStatus/list", "invalid_target", "CIMD proxy"} {
		if !strings.Contains(prompt, term) {
			t.Errorf("missing Codex setup guidance for %s", term)
		}
	}
	skill := get(root + "SKILL.md")
	if !strings.HasPrefix(skill, "---\nname: opscairn\ndescription: ") {
		t.Fatal("missing skill metadata")
	}
	var references strings.Builder
	for _, topic := range []string{"monitoring", "shell", "files", "databases", "memory-web", "troubleshooting"} {
		file := "references/" + topic + ".md"
		if !strings.Contains(skill, "("+file+")") || !strings.Contains(prompt, "("+testIssuer+root+file+")") {
			t.Errorf("missing setup or relative link to %s", file)
		}
		references.WriteString(get(root + file))
	}
	if strings.Contains(skill+references.String(), testIssuer) {
		t.Error("installed skill bound to one instance")
	}
	id := f.addDatabase(t, "setup")
	f.configureWeb(t)
	token := f.issueWithDatabases(t, f.admin, "monitor shell files.read files.write database.read database.write memory alerts web", `["101"]`, fmt.Sprintf(`["%s"]`, id))
	tools := f.rpc(t, token, "", nil).Result.Tools
	if len(tools) != 30 {
		t.Fatalf("expected full catalog, got %d tools", len(tools))
	}
	for _, tool := range tools {
		if !strings.Contains(references.String(), "`"+tool.Name+"`") {
			t.Errorf("undocumented tool %s", tool.Name)
		}
	}
	f.send(t, "GET", root+"references/other.md", "", "", 404)
	f.send(t, "POST", start, "", "", 404)
	for _, route := range []string{start, root + "SKILL.md"} {
		r := httptest.NewRequest("GET", "https://untrusted.example"+route, nil)
		r.Header.Set("X-Forwarded-Host", "panel.example.com")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Errorf("untrusted Host accepted on %s", route)
		}
	}
	f.send(t, "PUT", "/api/settings/mcp", `{"version":"2","enabled":false,"origin":"`+testIssuer+`"}`, f.adminLogin, 200)
	f.send(t, "GET", start, "", "", 404)
	f.send(t, "GET", root+"SKILL.md", "", "", 404)
}

func TestMCPServerIcons(t *testing.T) {
	f := newMCPFixture(t)
	token := f.issue(t, f.admin, "monitor", `["101"]`)
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	w := f.post(t, token, initialize, func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "untrusted.example") }, 200)
	var reply struct {
		Result struct{ ServerInfo sdk.Implementation }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	info := reply.Result.ServerInfo
	if info.WebsiteURL != testIssuer || info.Name != "OpsCairn" || len(info.Icons) != 2 {
		t.Fatal("missing MCP implementation metadata")
	}
	var light []byte
	for i, theme := range []sdk.IconTheme{sdk.IconThemeLight, sdk.IconThemeDark} {
		icon := info.Icons[i]
		path := "/api/agent-setup/icons/opscairn-" + string(theme) + ".png"
		if icon.Source != testIssuer+path || icon.Theme != theme || icon.MIMEType != "image/png" || !slices.Equal(icon.Sizes, []string{"128x128"}) {
			t.Errorf("invalid icon for theme %s", theme)
		}
		response := f.send(t, "GET", path, "", "", 200)
		image, err := png.DecodeConfig(bytes.NewReader(response.Body.Bytes()))
		if err != nil || image.Width != 128 || image.Height != 128 || response.Header().Get("Content-Type") != icon.MIMEType {
			t.Fatal("unexpected icon", err)
		}
		if i == 0 {
			light = response.Body.Bytes()
		} else if bytes.Equal(light, response.Body.Bytes()) {
			t.Error("missing dark icon variant")
		}
	}
	f.send(t, "GET", "/api/agent-setup/icons/unknown.png", "", "", 404)
}
