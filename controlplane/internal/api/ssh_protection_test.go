package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
)

const (
	protectionPath = "/api/ssh-gateway/protection"
	bansPath       = protectionPath + "/bans"
)

func (f *gateFixture) protectionConfig(t *testing.T) map[string]any {
	t.Helper()
	r := f.send(t, "GET", protectionPath, "", f.adminLogin, 200)
	var cfg map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if version, _ := cfg["version"].(string); version == "" || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("missing version or cache protection")
	}
	return cfg
}

func (f *gateFixture) writeProtection(t *testing.T, path string, input map[string]any, want int) {
	t.Helper()
	method := "PUT"
	if path == bansPath {
		method = "POST"
	}
	if _, ok := input["ticket"]; !ok && want < 300 {
		input["ticket"] = f.challenge(t, method, path, input)
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	f.send(t, method, path, string(body), f.adminLogin, want)
}

func (f *gateFixture) bans(t *testing.T, query string) sshgate.BanPage {
	t.Helper()
	r := f.send(t, "GET", bansPath+query, "", f.adminLogin, 200)
	var page sshgate.BanPage
	if err := json.Unmarshal(r.Body.Bytes(), &page); err != nil || page.Items == nil {
		t.Fatalf("invalid protection page: %v", err)
	}
	return page
}

func TestSSHProtectionAdministration(t *testing.T) {
	f := gatewayServerFixture(t)
	for _, route := range []struct{ path, method string }{{protectionPath, "PUT"}, {bansPath, "POST"}} {
		f.send(t, "GET", route.path, "", "", 401)
		f.send(t, "GET", route.path, "", f.memberLogin, 403)
		f.send(t, route.method, route.path, "{}", f.memberLogin, 403)
		f.send(t, route.method, route.path, `{"unexpected":true}`, f.adminLogin, 400)
		req := httptest.NewRequest(route.method, testIssuer+route.path, strings.NewReader("{}"))
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.adminLogin})
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://other.invalid")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("missing origin check for %s: %d", route.path, w.Code)
		}
	}
	for _, q := range []string{"?history=unknown", "?page=0", "?page_size=101", "?page_size=0", "?page=9223372036854775807"} {
		f.send(t, "GET", bansPath+q, "", f.adminLogin, 400)
	}
	for _, body := range []string{
		`{"ip":"192.0.2.18"}`, `{"ip":"192.0.2.18","minutes":null}`,
		`{"ip":"192.0.2.18","minutes":0,"release_id":"bad"}`, `{"ip":"192.0.2.0/24","minutes":15}`,
	} {
		f.send(t, "POST", bansPath, body, f.adminLogin, 400)
	}

	input := f.protectionConfig(t)
	if input["mode"] != "observe" || input["proxy_enabled"] != false || input["max_failures"] != float64(5) {
		t.Fatal("unexpected initial SSH protection policy")
	}
	input["proxy_enabled"] = true
	f.writeProtection(t, protectionPath, input, 400)
	input["trusted_proxies"] = []string{"192.0.2.4/32"}
	input["exemptions"] = []string{"2001:db8:abcd::/48"}
	input["ticket"] = f.challenge(t, "PUT", protectionPath, input)
	input["trusted_proxies"] = []string{"192.0.2.5/32"}
	f.writeProtection(t, protectionPath, input, 400)
	if f.protectionConfig(t)["proxy_enabled"] != false {
		t.Fatal("changed proxy address accepted on an unrelated verification ticket")
	}
	input["trusted_proxies"] = []string{"192.0.2.4/32"}
	f.writeProtection(t, protectionPath, input, 200)
	f.writeProtection(t, protectionPath, input, 409)
	saved := f.protectionConfig(t)
	if saved["proxy_enabled"] != true || saved["version"] == input["version"] {
		t.Fatal("new SSH protection policy missing")
	}
	var denials, failures, changes int
	err := f.db.QueryRow(`SELECT
 count(*) FILTER (WHERE action='authz.denied' AND detail->>'change_kind'='ssh_protection'),
 count(*) FILTER (WHERE action='ssh_gateway.protection.update.failed'),
 count(*) FILTER (WHERE action='ssh_gateway.protection.update') FROM audit_logs`).Scan(&denials, &failures, &changes)
	if err != nil || denials != 2 || failures != 1 || changes != 1 {
		t.Fatalf("audit denials=%d failures=%d changes=%d: %v", denials, failures, changes, err)
	}
}

func TestSSHManualBans(t *testing.T) {
	f := gatewayServerFixture(t)
	const ip = "192.0.2.6"
	input := map[string]any{"ip": ip, "minutes": 15, "reason": "test"}
	input["ticket"] = f.challenge(t, "POST", bansPath, input)
	input["minutes"] = 0
	f.writeProtection(t, bansPath, input, 400)
	if f.bans(t, "").Total != 0 {
		t.Fatal("finite ban verification authorized a permanent ban")
	}
	input["minutes"] = 15
	f.writeProtection(t, bansPath, input, 204)
	f.writeProtection(t, bansPath, map[string]any{"ip": "2001:db8::2", "minutes": 0}, 204)

	var timed, permanent sshgate.ProtectionBan
	for n := 1; n <= 2; n++ {
		p := f.bans(t, fmt.Sprintf("?history=false&page=%d&page_size=1", n))
		if p.Total != 2 || len(p.Items) != 1 {
			t.Fatalf("unexpected ban pagination: %+v", p)
		}
		row := p.Items[0]
		if row.Kind != "manual" || row.Actor != f.admin.Username || row.ID == "" || (row.IP == ip) != (row.ExpiresAt != nil) {
			t.Fatalf("invalid manual ban: %+v", row)
		}
		if row.IP == ip {
			timed = row
		} else {
			permanent = row
		}
	}
	if timed.Reason != "test" || permanent.IP != "2001:db8::2" {
		t.Fatal("missing timed or permanent ban")
	}
	release := map[string]any{"ip": ip, "release_id": timed.ID}
	release["ticket"] = f.challenge(t, "POST", bansPath, release)
	f.writeProtection(t, bansPath, map[string]any{
		"ip": permanent.IP, "release_id": permanent.ID, "ticket": release["ticket"],
	}, 400)
	f.writeProtection(t, bansPath, release, 204)
	if f.bans(t, "").Total != 1 {
		t.Fatal("release did not remove exactly one active ban")
	}
	history := f.bans(t, "?history=true")
	if len(history.Items) != 1 || history.Items[0].EndReason != "released" || history.Items[0].ID != timed.ID {
		t.Fatalf("missing release history: %+v", history)
	}
	f.writeProtection(t, bansPath, input, 400) // A spent ticket must not reinstate the ban.
	f.writeProtection(t, bansPath, map[string]any{"ip": ip, "minutes": 0}, 204)
	f.writeProtection(t, bansPath, release, 409)
	if f.bans(t, "").Total != 2 {
		t.Fatal("stale release removed replacement ban")
	}
}
