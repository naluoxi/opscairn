package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

func TestOutboundProxyAdminSettings(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(981)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	login := func(name, role string) string {
		t.Helper()
		user, pwd, err := audit.CreateUserWithRole(ctx, name, role)
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := audit.Authenticate(ctx, user.Username, pwd)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	admin, user := login("proxy-admin", "admin"), login("proxy-user", "user")
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	ai := aichat.New(db, ids, vault, access, audit).WithWebSearch()
	defer ai.Close()
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).
		WithAI(ai).WithSettings(systemsettings.New(db, audit).WithVault(vault)).Register(router)

	const modelKey = "fixture-model-key-only"
	const proxyPassword = "fixture-proxy-secret-only"
	request := func(token, method, path string, value any, want int) []byte {
		t.Helper()
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "http://fixture.invalid"+path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://fixture.invalid")
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, want)
		}
		body := w.Body.Bytes()
		for _, s := range []string{modelKey, proxyPassword, "Proxy-Authorization"} {
			if bytes.Contains(body, []byte(s)) {
				t.Fatal("secret in API response")
			}
		}
		return body
	}
	const models = "/api/ai/models"
	const jdbc = "/api/settings/jdbc-download"
	model := map[string]any{"name": "fixture", "protocol": "responses", "base_url": "https://fixture.invalid/v1", "model": "fixture", "max_output_tokens": 1024, "cache_mode": "default", "enabled": true, "api_key": modelKey}
	proxy := map[string]string{"type": "http", "address": "model-only.invalid:8080", "username": "synthetic", "password": proxyPassword}
	request(user, "POST", models, model, 403)
	request(user, "GET", models+"?manage=1", nil, 403)
	request(user, "GET", jdbc, nil, 403)
	request(user, "PUT", jdbc, map[string]string{"version": "0"}, 403)
	readJDBC := func() systemsettings.JDBCDownload {
		t.Helper()
		var cfg systemsettings.JDBCDownload
		if err := json.Unmarshal(request(admin, "GET", jdbc, nil, 200), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if cfg := readJDBC(); cfg.Version != 0 || cfg.Repository != jdbcworker.MavenCentral || cfg.Proxy != nil {
		t.Fatal("unexpected JDBC defaults")
	}
	var item struct{ ID idgen.ID }
	if err := json.Unmarshal(request(admin, "POST", models, model, 200), &item); err != nil || item.ID == 0 {
		t.Fatal("model creation failed")
	}
	const icons = "/api/settings/icon-service"
	request(user, "GET", icons, nil, 403)
	request(user, "PUT", icons, map[string]any{"version": "0", "proxy": proxy}, 403)
	iconConfig := func(method string, input any) systemsettings.IconServiceView {
		t.Helper()
		var cfg systemsettings.IconServiceView
		if err := json.Unmarshal(request(admin, method, icons, input, 200), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if cfg := iconConfig("GET", nil); cfg.Version != 0 || cfg.Proxy != nil {
		t.Fatal("unexpected icon service default")
	}
	iconProxy := map[string]string{"type": "socks5", "address": "icon-only.invalid:1080", "username": "synthetic", "password": proxyPassword}
	if cfg := iconConfig("PUT", map[string]any{"version": "0", "proxy": iconProxy}); cfg.Version != 1 ||
		cfg.Proxy == nil || cfg.Proxy.Address != iconProxy["address"] || !cfg.Proxy.HasPassword {
		t.Fatal("icon service proxy did not persist with redacted credentials")
	}
	if cfg := iconConfig("GET", nil); cfg.Proxy == nil || !cfg.Proxy.HasPassword || cfg.Proxy.Type != "socks5" {
		t.Fatal("icon service proxy did not round trip")
	}
	request(admin, "PUT", icons, map[string]any{"version": "0", "proxy": iconProxy}, 409)
	if cfg := readJDBC(); cfg.Version != 0 || cfg.Proxy != nil {
		t.Fatal("icon service changed JDBC settings")
	}
	var stored string
	if err := db.QueryRowContext(ctx, "SELECT value::text FROM system_settings WHERE key='ai.icon_service'").Scan(&stored); err != nil ||
		bytes.Contains([]byte(stored), []byte(proxyPassword)) {
		t.Fatal("icon proxy persisted a plaintext credential")
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO ai_conversations(id,user_id,model_id,model_version,title) SELECT 100,id,$1,1,'Fixture' FROM users WHERE username='proxy-admin'", item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO ai_turns(id,conversation_id,user_id,input,status,segments)
SELECT 100,100,id,'fixture','completed','[{"type":"web_sources","web_sources":[{"id":"W2s.1","origin_id":"W2s.1","url":"http://127.0.0.1/admin"}]}]'::jsonb
FROM users WHERE username='proxy-admin'`); err != nil {
		t.Fatal(err)
	}
	const icon = "/api/ai/web-source-icons/W2s.1"
	request("", "GET", icon, nil, 401)
	request(user, "GET", icon, nil, 404)
	request(admin, "GET", icon+"?url=www.google.com", nil, 404)
	request(admin, "GET", icon, nil, 204)
	modelPath := fmt.Sprintf("%s/%d", models, item.ID)
	readModel := func() *outboundproxy.View {
		t.Helper()
		var list []aichat.Model
		if err := json.Unmarshal(request(admin, "GET", models+"?manage=1", nil, 200), &list); err != nil || len(list) != 1 {
			t.Fatal("invalid admin view")
		}
		return list[0].Proxy
	}
	if readModel() != nil {
		t.Fatal("unexpected proxy on model without configuration")
	}
	delete(model, "api_key")
	model["proxy"] = proxy
	request(user, "PUT", modelPath, model, 403)
	request(admin, "PUT", modelPath, model, 200)
	if p := readModel(); p == nil || !p.HasPassword || p.Address != proxy["address"] {
		t.Fatal("saved model setting missing")
	}
	public := request(user, "GET", models, nil, 200)
	if bytes.Contains(public, []byte(`"proxy"`)) || bytes.Contains(public, []byte(proxy["address"])) {
		t.Fatal("ordinary model view included admin setting")
	}
	delete(model, "proxy")
	request(admin, "PUT", modelPath, model, 200)
	if !readModel().HasPassword {
		t.Fatal("legacy model update discarded proxy")
	}

	const mirror = "https://packages.invalid/repository/releases"
	jdbcProxy := map[string]string{"type": "socks5", "address": "jdbc-only.invalid:1080", "username": "synthetic", "password": proxyPassword}
	request(admin, "PUT", jdbc, map[string]any{"proxy": jdbcProxy, "repository": mirror, "version": "0"}, 200)
	request(admin, "PUT", jdbc, map[string]any{"proxy": map[string]string{"type": "none"}, "version": "0"}, 409)
	request(admin, "PUT", jdbc, map[string]any{"repository": "http://mirror.invalid", "version": "1"}, 400)
	if p := readJDBC(); p.Proxy == nil || p.Proxy.Address != jdbcProxy["address"] || !p.Proxy.HasPassword || p.Version != 1 || p.Repository != mirror {
		t.Fatal("conflict or invalid update modified JDBC settings")
	}
	var modelCipher, jdbcCipher []byte
	if err := db.QueryRow("SELECT encrypted_proxy FROM ai_models WHERE id=$1", item.ID).Scan(&modelCipher); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT encrypted_proxy FROM jdbc_download_settings WHERE singleton").Scan(&jdbcCipher); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{modelCipher, jdbcCipher} {
		if len(b) == 0 || bytes.Contains(b, []byte(proxyPassword)) {
			t.Fatal("secret was not encrypted")
		}
	}
	if _, err := outboundproxy.Open(vault, "system:jdbc-download-proxy", modelCipher); err == nil {
		t.Fatal("model ciphertext accepted for JDBC")
	}
	delete(jdbcProxy, "password")
	request(admin, "PUT", jdbc, map[string]any{"proxy": jdbcProxy, "version": "1"}, 200)
	if p := readJDBC(); p.Repository != mirror || !p.Proxy.HasPassword {
		t.Fatal("partial update discarded settings")
	}
	jdbcProxy["password"] = ""
	request(admin, "PUT", jdbc, map[string]any{"proxy": jdbcProxy, "version": "2"}, 200)
	if readJDBC().Proxy.HasPassword || !readModel().HasPassword {
		t.Fatal("JDBC password clear crossed scopes")
	}
	model["proxy"] = map[string]string{"type": "none"}
	request(admin, "PUT", modelPath, model, 200)
	if readModel() != nil || readJDBC().Proxy == nil {
		t.Fatal("model disable crossed scopes")
	}
	request(admin, "PUT", jdbc, map[string]any{"proxy": map[string]string{"type": "none"}, "repository": "", "version": "3"}, 200)
	if p := readJDBC(); p.Proxy != nil || p.Repository != jdbcworker.MavenCentral || p.Version != 4 {
		t.Fatal("failed to restore defaults")
	}
	const github = "/api/settings/github-download"
	for _, method := range []string{"GET", "POST", "DELETE"} {
		request(user, method, github+"/cache", nil, 403)
	}
	request(user, "POST", github+"/test", nil, 403)
	request(admin, "POST", github+"/test", nil, 503)
	request(admin, "GET", github+"/cache", nil, 200)
	request(admin, "POST", github+"/cache", nil, 503)
	request(admin, "DELETE", github+"/cache", nil, 503)
	request(user, "GET", github, nil, 403)
	request(user, "PUT", github, map[string]string{"version": "0"}, 403)
	readGitHub := func() systemsettings.GitHubDownloadView {
		t.Helper()
		var cfg systemsettings.GitHubDownloadView
		if err := json.Unmarshal(request(admin, "GET", github, nil, 200), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if cfg := readGitHub(); cfg.Version != 0 || cfg.Proxy != nil || cfg.GHProxy != "" {
		t.Fatal("unexpected GitHub download defaults")
	}
	const prefix = "https://mirror.invalid/github"
	ghProxy := map[string]string{"type": "http", "address": "fixture.invalid:1080", "username": "test", "password": proxyPassword}
	request(admin, "PUT", github, map[string]any{"version": "0", "gh_proxy": prefix + "/", "proxy": ghProxy}, 200)
	request(admin, "PUT", github, map[string]string{"version": "0", "gh_proxy": ""}, 409)
	request(admin, "PUT", github, map[string]string{"version": "1", "gh_proxy": "http://mirror.invalid"}, 400)
	delete(ghProxy, "password")
	request(admin, "PUT", github, map[string]any{"version": "1", "proxy": ghProxy}, 200)
	if cfg := readGitHub(); cfg.GHProxy != prefix || cfg.Proxy == nil || !cfg.Proxy.HasPassword || cfg.Version != 2 {
		t.Fatal("GitHub setting update did not preserve the prefix and saved credential")
	}
	if err := db.QueryRowContext(ctx, "SELECT value::text FROM system_settings WHERE key='github.download'").Scan(&stored); err != nil ||
		bytes.Contains([]byte(stored), []byte(proxyPassword)) {
		t.Fatal("GitHub proxy persisted a plaintext credential")
	}
	ghProxy["password"] = ""
	request(admin, "PUT", github, map[string]any{"version": "2", "proxy": ghProxy}, 200)
	if cfg := readGitHub(); cfg.Proxy == nil || cfg.Proxy.HasPassword || !iconConfig("GET", nil).Proxy.HasPassword {
		t.Fatal("GitHub password clear crossed scopes")
	}
	request(admin, "PUT", github, map[string]any{"version": "3", "gh_proxy": "", "proxy": map[string]string{"type": "none"}}, 200)
	if cfg := readGitHub(); cfg.GHProxy != "" || cfg.Proxy != nil || cfg.Version != 4 {
		t.Fatal("GitHub defaults not restored")
	}
	const cimd = "/api/settings/mcp/cimd-proxy"
	request(user, "GET", cimd, nil, 403)
	request(user, "PUT", cimd, map[string]string{"version": "0"}, 403)
	readCIMD := func() systemsettings.CIMDProxyView {
		var view systemsettings.CIMDProxyView
		if err := json.Unmarshal(request(admin, "GET", cimd, nil, 200), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if v := readCIMD(); v.Proxy != nil || v.Version != 0 {
		t.Fatal("unexpected default CIMD proxy")
	}
	request(admin, "PUT", cimd, map[string]any{"version": "0", "proxy": map[string]string{"type": "http"}}, 400)
	cp := map[string]string{"type": "http", "address": "cimd.invalid:8080", "username": "qa", "password": proxyPassword}
	update := map[string]any{"version": "0", "proxy": cp}
	request(admin, "PUT", cimd, update, 200)
	request(admin, "PUT", cimd, update, 409)
	if v := readCIMD(); v.Proxy == nil || !v.Proxy.HasPassword || v.Version != 1 {
		t.Fatal("CIMD proxy not saved")
	}
	if err := db.QueryRowContext(ctx, "SELECT value::text FROM system_settings WHERE key='mcp.cimd_proxy'").Scan(&stored); err != nil || bytes.Contains([]byte(stored), []byte(proxyPassword)) || bytes.Contains([]byte(stored), []byte(cp["address"])) {
		t.Fatal("expected encrypted CIMD proxy")
	}
	delete(cp, "password")
	cp["type"] = "socks5"
	update["version"] = "1"
	request(admin, "PUT", cimd, update, 200)
	if v := readCIMD(); v.Proxy == nil || v.Proxy.HasPassword || v.Proxy.Type != "socks5" {
		t.Fatal("CIMD proxy credential crossed protocols")
	}
	request(admin, "PUT", cimd, map[string]any{"version": "2", "proxy": map[string]string{"type": "none"}}, 200)
	if v := readCIMD(); v.Proxy != nil || v.Version != 3 {
		t.Fatal("CIMD proxy not reset")
	}
	var count, leaked int
	if err := db.QueryRow(`SELECT count(*),count(*) FILTER (WHERE to_jsonb(a)::text LIKE '%fixture-proxy-secret-only%' OR to_jsonb(a)::text LIKE '%fixture-model-key-only%' OR to_jsonb(a)::text LIKE '%Proxy-Authorization%')
FROM audit_logs a WHERE action IN ('ai.model.save','system.setting.update')`).Scan(&count, &leaked); err != nil || count != 16 || leaked != 0 {
		t.Fatal("unexpected audit count or secret in audit", count, err)
	}
}
