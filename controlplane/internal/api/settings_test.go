package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

func TestSystemSettingsHTTPAuthorizationAndUpdates(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(984)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, adminPassword, err := audit.CreateUserWithRole(ctx, "settings-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, userPassword, err := audit.CreateUser(ctx, "settings-user")
	if err != nil {
		t.Fatal(err)
	}
	login := func(user *auth.User, password string) string {
		t.Helper()
		_, token, err := audit.Authenticate(ctx, user.Username, password)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	adminToken, userToken := login(admin, adminPassword), login(user, userPassword)
	if _, err := db.Exec(`
INSERT INTO ai_models (id,name,protocol,base_url,model,system_prompt,cache_mode,encrypted_key,max_output_tokens,enabled)
VALUES
    (201,'review','responses','https://example.invalid','review-model','','default','model-key-ciphertext'::bytea,1000,true),
    (202,'disabled','responses','https://example.invalid','review-model','','default','model-key-ciphertext'::bytea,1000,false)`); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).
		WithSettings(systemsettings.New(db, audit)).Register(router)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	request := func(token, method, path, payload, origin string, expected int) ([]byte, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, bytes.NewBufferString(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != expected {
			t.Fatalf("%s %s status=%d want=%d: %s", method, path, response.StatusCode, expected, body)
		}
		if bytes.Contains(body, []byte("model-key-ciphertext")) || bytes.Contains(body, []byte("https://example.invalid")) {
			t.Fatal("model configuration leaked through settings response")
		}
		return body, response.Header
	}
	path := "/api/settings/" + systemsettings.ApprovalReviewModelID
	request("", "GET", "/api/settings", "", "", 401)
	request("", "PUT", path, `{"value":"201","version":"0"}`, server.URL, 401)
	request(userToken, "GET", "/api/settings", "", "", 403)
	request(userToken, "PUT", path, `{"value":"201","version":"0"}`, server.URL, 403)
	body, headers := request(adminToken, "GET", "/api/settings", "", "", 200)
	if headers.Get("Cache-Control") != "private, no-store" {
		t.Fatal("settings response permits caching")
	}
	var initial []systemsettings.Setting
	if err := json.Unmarshal(body, &initial); err != nil || len(initial) != 3 || initial[0].Key != systemsettings.ApprovalReviewModelID || initial[0].Version != 0 || string(initial[0].Value) != "null" {
		t.Fatalf("unexpected initial settings: %s: %v", body, err)
	}
	if initial[1].Key != systemsettings.PersonalSpaceDefaultCapacityBytes || initial[1].Version != 0 || string(initial[1].Value) != `"10737418240"` {
		t.Fatalf("personal-space default missing: %s", body)
	}
	if initial[2].Key != systemsettings.Watermark || initial[2].Version != 0 || string(initial[2].Value) != `{"enabled":false,"text":"","gap_x":160,"gap_y":120,"angle":-22}` {
		t.Fatalf("watermark default missing: %s", body)
	}
	for _, origin := range []string{"https://untrusted.example", "null"} {
		request(adminToken, "PUT", path, `{"value":"201","version":"0"}`, origin, 403)
	}
	body, _ = request(adminToken, "PUT", path, `{"value":"201","version":"0"}`, server.URL, 200)
	var saved systemsettings.Setting
	if err := json.Unmarshal(body, &saved); err != nil || saved.Version != 1 || string(saved.Value) != `"201"` || saved.UpdatedBy == nil || *saved.UpdatedBy != admin.ID || saved.UpdatedAt == nil {
		t.Fatalf("saved setting metadata: %s: %v", body, err)
	}
	body, _ = request(adminToken, "PUT", path, `{"value":null,"version":"0"}`, server.URL, 409)
	if !bytes.Contains(body, []byte(`"code":"setting_changed"`)) {
		t.Fatal("stale update lacks stable conflict code", string(body))
	}
	for _, payload := range []string{
		`{"value":201,"version":"1"}`,
		`{"value":true,"version":"1"}`,
		`{"value":{},"version":"1"}`,
		`{"value":[],"version":"1"}`,
		`{"value":"0","version":"1"}`,
		`{"value":"202","version":"1"}`,
		`{"value":"999","version":"1"}`,
		`{"value":"201","version":"-1"}`,
		`{"version":"1"}`,
		`{"value":`,
	} {
		body, _ = request(adminToken, "PUT", path, payload, server.URL, 400)
		if !bytes.Contains(body, []byte(`"code":"invalid_setting"`)) {
			t.Fatal("invalid update lacks stable error code", string(body))
		}
	}
	request(adminToken, "PUT", "/api/settings/arbitrary.secret", `{"value":"201","version":"0"}`, server.URL, 400)
	body, _ = request(adminToken, "PUT", path, `{"value":null,"version":"1"}`, server.URL, 200)
	if err := json.Unmarshal(body, &saved); err != nil || saved.Version != 2 || string(saved.Value) != "null" {
		t.Fatalf("clear review model: %s: %v", body, err)
	}
	capacityPath := "/api/settings/" + systemsettings.PersonalSpaceDefaultCapacityBytes
	request(userToken, "PUT", capacityPath, `{"value":"536870912","version":"0"}`, server.URL, 403)
	body, _ = request(adminToken, "PUT", capacityPath, `{"value":"536870912","version":"0"}`, server.URL, 200)
	if err := json.Unmarshal(body, &saved); err != nil || saved.Version != 1 || string(saved.Value) != `"536870912"` {
		t.Fatalf("saved capacity default: %s: %v", body, err)
	}
	request(adminToken, "PUT", capacityPath, `{"value":"1073741824","version":"0"}`, server.URL, 409)
	for _, value := range []string{`null`, `536870912`, `"268435455"`, `"17592186044417"`, `"0536870912"`} {
		request(adminToken, "PUT", capacityPath, `{"value":`+value+`,"version":"1"}`, server.URL, 400)
	}
	shortcutPath := "/api/settings/" + systemsettings.SQLFormatShortcut
	shortcutValue := `{"value":{"windows_linux":"Ctrl+Alt+L","mac":"Ctrl+Cmd+L"},"version":"0"}`
	request("", "GET", "/api/settings/sql-editor", "", "", 401)
	request(userToken, "PUT", shortcutPath, shortcutValue, server.URL, 403)
	request(adminToken, "PUT", shortcutPath, shortcutValue, "https://untrusted.example", 403)
	request(adminToken, "PUT", shortcutPath, shortcutValue, server.URL, 200)
	request(adminToken, "PUT", shortcutPath, shortcutValue, server.URL, 409)
	request(adminToken, "PUT", shortcutPath, `{"value":{"windows_linux":"Ctrl+L","mac":"Ctrl+Cmd+L"},"version":"1"}`, server.URL, 400)
	if _, err := db.Exec(`INSERT INTO system_settings(key,value,version,updated_by) VALUES('private.test', '"hidden-value"'::jsonb, 1, $1)`, admin.ID); err != nil {
		t.Fatal(err)
	}
	body, headers = request(userToken, "GET", "/api/settings/sql-editor", "", "", 200)
	var publicConfig map[string]json.RawMessage
	if err := json.Unmarshal(body, &publicConfig); err != nil || len(publicConfig) != 2 || publicConfig["version"] == nil || publicConfig["format_shortcut"] == nil || bytes.Contains(body, []byte("hidden-value")) || bytes.Contains(body, []byte("approval")) {
		t.Fatalf("SQL editor whitelist leaked unrelated settings: %s: %v", body, err)
	}
	var shortcuts map[string]string
	if err := json.Unmarshal(publicConfig["format_shortcut"], &shortcuts); err != nil || len(shortcuts) != 2 || shortcuts["windows_linux"] != "Ctrl+Alt+L" || shortcuts["mac"] != "Ctrl+Cmd+L" || headers.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("SQL editor defaults/cache contract: %s: %v", body, err)
	}
	watermarkPath := "/api/settings/" + systemsettings.Watermark
	watermarkValue := `{"enabled":true,"text":"研发 <b>plain</b>","gap_x":0,"gap_y":500,"angle":-90}`
	watermarkPayload := `{"value":` + watermarkValue + `,"version":"0"}`
	request("", "GET", "/api/settings/watermark", "", "", 401)
	body, headers = request(userToken, "GET", "/api/settings/watermark", "", "", 200)
	if err := json.Unmarshal(body, &saved); err != nil || saved.Key != systemsettings.Watermark || saved.Version != 0 || string(saved.Value) != `{"enabled":false,"text":"","gap_x":160,"gap_y":120,"angle":-22}` || saved.UpdatedBy != nil || saved.UpdatedAt != nil || headers.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("public watermark default/cache contract: %s: %v", body, err)
	}
	request(userToken, "PUT", watermarkPath, watermarkPayload, server.URL, 403)
	request(adminToken, "PUT", watermarkPath, watermarkPayload, "https://untrusted.example", 403)
	request(adminToken, "PUT", watermarkPath, watermarkPayload, server.URL, 200)
	request(adminToken, "PUT", watermarkPath, watermarkPayload, server.URL, 409)
	for _, value := range []string{
		`null`, `{}`, `{"enabled":true,"text":"","gap_x":160,"gap_y":120,"angle":-22,"html":true}`,
		`{"enabled":true,"text":"line\nbreak","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":1.5,"gap_y":120,"angle":-22}`,
	} {
		request(adminToken, "PUT", watermarkPath, `{"value":`+value+`,"version":"1"}`, server.URL, 400)
	}
	body, headers = request(userToken, "GET", "/api/settings/watermark", "", "", 200)
	var watermark systemsettings.WatermarkConfig
	var watermarkFields map[string]json.RawMessage
	if err := json.Unmarshal(body, &saved); err != nil || saved.Key != systemsettings.Watermark || saved.Version != 1 || saved.UpdatedBy == nil || *saved.UpdatedBy != admin.ID || json.Unmarshal(saved.Value, &watermark) != nil || watermark.Text != "研发 <b>plain</b>" || !watermark.Enabled || watermark.GapX != 0 || watermark.GapY != 500 || watermark.Angle != -90 {
		t.Fatalf("saved watermark readback: %s: %v", body, err)
	}
	if err := json.Unmarshal(body, &watermarkFields); err != nil || len(watermarkFields) != 5 || bytes.Contains(body, []byte("hidden-value")) || bytes.Contains(body, []byte("approval")) || bytes.Contains(body, []byte("format_shortcut")) || headers.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("public watermark leaked unrelated settings: %s: %v", body, err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='system.setting.update'").Scan(&count); err != nil || count != 5 {
		t.Fatalf("update audit count=%d: %v", count, err)
	}
	if _, err := db.Exec("UPDATE users SET role='user' WHERE id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	request(adminToken, "GET", "/api/settings", "", "", 403)
	request(adminToken, "PUT", path, `{"value":"201","version":"2"}`, server.URL, 403)
	request(adminToken, "PUT", watermarkPath, `{"value":`+watermarkValue+`,"version":"1"}`, server.URL, 403)
	if _, err := db.Exec("UPDATE users SET enabled=false WHERE id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	request(userToken, "GET", "/api/settings/watermark", "", "", 401)
}
