package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/api/agentsetup"
)

func TestAgentSetupSkillBundle(t *testing.T) {
	const root = "skills/opscairn/"
	read := func(path string) string {
		t.Helper()
		b, err := agentsetup.Files.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	prompt := read("prompt.md")
	update := read("skills-update.md")
	skill := read(root + "SKILL.md")
	files, err := fs.Glob(agentsetup.Files, root+"references/*.md")
	if err != nil {
		t.Fatal(err)
	}
	const linkPrefix = "]({{ORIGIN}}/api/agent-setup/skills/opscairn/"
	if len(files)+1 != 9 || !strings.Contains(prompt, "nine Markdown files") {
		t.Fatal("expected nine skill downloads including SKILL.md")
	}
	for name, guide := range map[string]string{"install": prompt, "update": update} {
		if strings.Count(guide, linkPrefix) != 9 {
			t.Errorf("expected nine skill downloads in %s guide", name)
		}
		for _, term := range []string{"~/.gemini/config/skills/opscairn/", "/skills reload", "$CODEX_HOME/skills/opscairn/", "opencode debug paths", "byte for byte"} {
			if !strings.Contains(guide, term) {
				t.Errorf("missing %q in %s guide", term, name)
			}
		}
	}
	for _, path := range append(files, root+"SKILL.md") {
		file := strings.TrimPrefix(path, root)
		if strings.Count(prompt, linkPrefix+file+")") != 1 || strings.Count(update, linkPrefix+file+")") != 1 {
			t.Errorf("expected one download link for %s", file)
		}
		if file != "SKILL.md" && !strings.Contains(skill, "("+file+")") {
			t.Errorf("missing relative link to %s", file)
		}
	}
	for _, term := range []string{"explicit user authorization", "Never send a private key", "Stop on refusal"} {
		if !strings.Contains(skill, term) {
			t.Errorf("missing administrator safety instruction %q", term)
		}
	}
	gateway := read(root + "references/ssh-gateway.md")
	forward := read(root + "references/port-forwarding.md")
	for _, term := range []string{
		"`ssh.certificates`", "`asset_list`", "`asset_list_execution_targets`",
		"`ssh_issue_certificate`", "`ssh_list_certificates`", "`ssh_revoke_certificate`",
		"ssh-keygen -q -t ed25519", "data.key_fingerprint", "data.fingerprint", "data.login",
		"StrictHostKeyChecking=yes", "IdentitiesOnly=yes", "CertificateFile=", "ControlPath=none",
		"(port-forwarding.md)", "exec_available", "sftp_available", "ssh -T", "scp -O", "rsync",
	} {
		if !strings.Contains(gateway, term) {
			t.Errorf("SSH guide missing %q", term)
		}
	}
	for _, term := range []string{"(ssh-gateway.md)", "-N -o ExitOnForwardFailure=yes -L ", "-N -o ExitOnForwardFailure=yes -R ", "GatewayPorts"} {
		if !strings.Contains(forward, term) {
			t.Errorf("port forwarding guide missing %q", term)
		}
	}
}

func TestAgentSetupDocuments(t *testing.T) {
	f := newMCPFixture(t)
	const path = "/api/agent-setup/"
	const root = path + "skills/opscairn/"
	const start = path + "prompt.md"
	const upgrade = path + "skills-update.md"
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
	update := get(upgrade)
	if !strings.Contains(prompt, testIssuer+upgrade) || !strings.Contains(update, testIssuer+root+"SKILL.md") {
		t.Fatal("missing same-origin skill upgrade links")
	}
	for _, term := range []string{"~/.gemini/config/mcp_config.json", "agy mcp add --type http opscairn '" + testResource + "'", "https://antigravity.google/oauth-callback", "serverUrl"} {
		if !strings.Contains(prompt, term) {
			t.Errorf("missing Antigravity setup guidance for %s", term)
		}
	}
	if !strings.Contains(prompt, "~/.codex/skills/opscairn/") || !strings.Contains(prompt, "$CODEX_HOME/skills/opscairn/") ||
		strings.Contains(prompt, ".agents/skills/") {
		t.Fatal("Codex must install the skill in its own home directory")
	}
	for _, term := range []string{testResource, "Codex CLI", "Claude Code", "OpenCode", "Cursor", testIssuer + root + "SKILL.md", "`ssh.certificates`"} {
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
	routes := []string{start, upgrade, root + "SKILL.md"}
	var references strings.Builder
	for _, topic := range []string{"monitoring", "shell", "ssh-gateway", "port-forwarding", "files", "databases", "memory", "troubleshooting"} {
		file := "references/" + topic + ".md"
		if !strings.Contains(prompt, "("+testIssuer+root+file+")") {
			t.Errorf("missing setup link to %s", file)
		}
		routes = append(routes, root+file)
		references.WriteString(get(root + file))
	}
	if strings.Contains(skill+references.String(), testIssuer) {
		t.Error("installed skill bound to one instance")
	}
	id := f.addDatabase(t, "setup")
	token := f.issueWithDatabases(t, f.admin, "monitor shell files.read files.write database.read database.write memory alerts assets.create database.create credentials.manage", `["101"]`, fmt.Sprintf(`["%s"]`, id))
	tools := f.rpc(t, token, "", nil).Result.Tools
	if len(tools) != 36 {
		t.Fatalf("expected 36 tools for a grant without ssh.certificates, got %d", len(tools))
	}
	for _, tool := range tools {
		if strings.HasPrefix(tool.Name, "ssh_") {
			t.Errorf("grant without ssh.certificates unexpectedly includes %s", tool.Name)
		}
		if !strings.Contains(references.String(), "`"+tool.Name+"`") {
			t.Errorf("undocumented tool %s", tool.Name)
		}
	}
	f.send(t, "GET", root+"references/other.md", "", "", 404)
	f.send(t, "GET", path+"bundle.go", "", "", 404)
	f.send(t, "POST", start, "", "", 404)
	for _, route := range routes {
		r := httptest.NewRequest("GET", "https://untrusted.example"+route, nil)
		r.Header.Set("X-Forwarded-Host", "panel.example.com")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Errorf("untrusted Host accepted on %s", route)
		}
	}
	f.send(t, "PUT", "/api/settings/mcp", `{"version":"2","enabled":false,"origin":"`+testIssuer+`"}`, f.adminLogin, 200)
	for _, route := range routes {
		f.send(t, "GET", route, "", "", 404)
	}
}

func TestMCPServerIcons(t *testing.T) {
	f := newMCPFixture(t)
	token := f.issue(t, f.admin, "monitor", `["101"]`)
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	w := f.post(t, token, initialize, func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "untrusted.example") }, 200)
	var reply struct {
		Result struct {
			ServerInfo   sdk.Implementation
			Instructions string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	info := reply.Result.ServerInfo
	skillVersion, err := agentsetup.SkillVersion()
	if err != nil {
		t.Fatal(err)
	}
	if info.Version == "" || info.Version != agentapi.ServerVersion() {
		t.Fatalf("MCP version %q does not match the Panel", info.Version)
	}
	for _, term := range []string{"OpsCairn Server version: " + info.Version, "OpsCairn Skills version: " + skillVersion, "Skills update guide: " + testIssuer + "/api/agent-setup/skills-update.md"} {
		if !strings.Contains(reply.Result.Instructions, term) {
			t.Errorf("missing MCP server instructions %q", term)
		}
	}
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
