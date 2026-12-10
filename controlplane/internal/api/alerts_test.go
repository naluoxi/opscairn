package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/alertnotify"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

func TestMonitoringAlertsHTTPPermissionsAndWebhook(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(970)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, password, err := audit.CreateUserWithRole(ctx, "alerts-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, err := audit.Authenticate(ctx, admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	reader, password, err := audit.CreateUser(ctx, "alerts-reader")
	if err != nil {
		t.Fatal(err)
	}
	_, readerToken, err := audit.Authenticate(ctx, reader.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	notifications := alertnotify.New(db, vault, audit, ids)
	alerts := monitoralerts.NewService(db, ids, access, audit, notifications)
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).
		WithMonitoringAlerts(alerts, notifications).Register(router)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	const webhookToken = "isolated-alerts-http-test-token"
	var deliveries atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveries.Add(1)
		if r.Header.Get("X-OpsCairn-Token") != webhookToken || r.Header.Get("Authorization") != "" {
			t.Error("Webhook did not use the configured shared-token header")
			w.WriteHeader(403)
			return
		}
		var payload struct {
			SchemaVersion int    `json:"schema_version"`
			EventID       string `json:"event_id"`
			EventType     string `json:"event_type"`
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.SchemaVersion != 1 || payload.EventID == "" || payload.EventType != "monitoring.webhook.test" {
			t.Error("invalid Webhook test envelope")
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(receiver.Close)
	request := func(token, method, path, payload, origin string, expected int) []byte {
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
		if bytes.Contains(body, []byte(webhookToken)) {
			t.Fatal("Webhook token leaked in an API response")
		}
		if response.StatusCode != expected {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, path, response.StatusCode, expected, body)
		}
		if token != "" && response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("alert API response permits caching")
		}
		return body
	}
	request("", "GET", "/api/alerts/events", "", "", 401)
	for _, path := range []string{"/rules", "/webhook", "/deliveries"} {
		request(readerToken, "GET", "/api/alerts"+path, "", "", 403)
	}
	request(readerToken, "PUT", "/api/alerts/webhook", `{}`, server.URL, 403)
	request(readerToken, "POST", "/api/alerts/webhook/test", `{"version":"1"}`, server.URL, 403)
	request(readerToken, "PUT", "/api/alerts/rules/cpu", `{}`, server.URL, 403)
	request(adminToken, "PUT", "/api/alerts/webhook", `{}`, "https://untrusted.invalid", 403)
	if deliveries.Load() != 0 {
		t.Fatal("unauthorized configuration or test sent a network request")
	}
	configJSON, err := json.Marshal(map[string]any{"enabled": true, "url": receiver.URL, "secret": webhookToken, "version": "0"})
	if err != nil {
		t.Fatal(err)
	}
	body := request(adminToken, "PUT", "/api/alerts/webhook", string(configJSON), server.URL, 200)
	var config alertnotify.Config
	if json.Unmarshal(body, &config) != nil || config.Version != 1 || !config.HasSecret || !config.Enabled {
		t.Fatal("Webhook configuration did not persist")
	}
	request(adminToken, "GET", "/api/alerts/webhook", "", "", 200)
	request(adminToken, "PUT", "/api/alerts/webhook", string(configJSON), server.URL, 409)
	request(adminToken, "POST", "/api/alerts/webhook/test", `{"version":"1","url":"http://untrusted.invalid"}`, server.URL, 400)
	if deliveries.Load() != 0 {
		t.Fatal("saving configuration or supplying an arbitrary test target sent a request")
	}
	request(adminToken, "POST", "/api/alerts/webhook/test", `{"version":"0"}`, server.URL, 409)
	body = request(adminToken, "POST", "/api/alerts/webhook/test", `{"version":"1"}`, server.URL, 200)
	var result alertnotify.TestResult
	if json.Unmarshal(body, &result) != nil || result.Status != "delivered" || deliveries.Load() != 1 {
		t.Fatal("explicit saved-configuration test was not delivered once")
	}
	request(adminToken, "GET", "/api/alerts/deliveries", "", "", 200)
	request(readerToken, "GET", "/api/alerts/events?limit=0", "", "", 400)
	request(readerToken, "GET", "/api/alerts/events?before_id=-1", "", "", 400)
	request(readerToken, "GET", "/api/alerts/events?state=invalid", "", "", 400)
	body = request(adminToken, "GET", "/api/alerts/rules", "", "", 200)
	var rules []monitoralerts.Rule
	if json.Unmarshal(body, &rules) != nil || len(rules) != 14 {
		t.Fatal("four global rules were not returned")
	}
	ruleJSON := `{"version":"1","enabled":true,"threshold":90,"recovery_threshold":80,"hold_seconds":60}`
	request(adminToken, "PUT", "/api/alerts/rules/cpu", ruleJSON, server.URL, 200)
	request(adminToken, "PUT", "/api/alerts/rules/cpu", ruleJSON, server.URL, 409)
	request(adminToken, "PUT", "/api/alerts/rules/memory", ruleJSON+` {}`, server.URL, 400)
	// New host-scoped endpoints enforce current ACL, administrator writes,
	// strict bodies, CAS, same origin and durable audit facts over real HTTP.
	if _, err := db.Exec(`INSERT INTO hosts(id,name) VALUES(8101,'host alert HTTP fixture'),(8102,'other host')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO host_grants(user_id,host_id) VALUES($1,8101)`, reader.ID); err != nil {
		t.Fatal(err)
	}
	readerBody := request(readerToken, "GET", "/api/alerts/hosts/8101", "", "", 200)
	if bytes.Contains(readerBody, []byte("default_rule")) {
		t.Fatal("reader received administrator-only global defaults")
	}
	request(readerToken, "GET", "/api/alerts/hosts/8102", "", "", 403)
	request(readerToken, "PUT", "/api/alerts/hosts/8101/rules/cpu", `{}`, server.URL, 403)
	overrideJSON := `{"version":"0","enabled":true,"threshold":75,"recovery_threshold":65,"hold_seconds":0,"inherited":false}`
	request(adminToken, "PUT", "/api/alerts/hosts/8101/rules/cpu", overrideJSON, "https://untrusted.invalid", 403)
	request(adminToken, "PUT", "/api/alerts/hosts/8101/rules/cpu", overrideJSON, server.URL, 200)
	request(adminToken, "PUT", "/api/alerts/hosts/8101/rules/cpu", overrideJSON, server.URL, 409)
	request(adminToken, "PUT", "/api/alerts/hosts/8101/rules/cpu", `{"version":"1","inherited":true}`, server.URL, 200)
	maintenanceJSON, err := json.Marshal(map[string]any{"version": "0", "ends_at": time.Now().Add(time.Hour), "reason": "patch restart"})
	if err != nil {
		t.Fatal(err)
	}
	request(readerToken, "PUT", "/api/alerts/hosts/8101/maintenance", string(maintenanceJSON), server.URL, 403)
	request(adminToken, "PUT", "/api/alerts/hosts/8101/maintenance", `{"version":"0","unknown":true}`, server.URL, 400)
	request(adminToken, "PUT", "/api/alerts/hosts/8101/maintenance", string(maintenanceJSON), server.URL, 200)
	request(adminToken, "PUT", "/api/alerts/hosts/8101/maintenance", string(maintenanceJSON), server.URL, 409)
	request(adminToken, "POST", "/api/alerts/hosts/8101/maintenance/end", `{"version":"1"}`, server.URL, 200)
	if _, err := db.Exec(`DELETE FROM host_grants WHERE user_id=$1`, reader.ID); err != nil {
		t.Fatal(err)
	}
	request(readerToken, "GET", "/api/alerts/hosts/8101", "", "", 403)
	var auditCount int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action LIKE 'monitor.maintenance.%' AND detail->>'context'='patch restart' AND detail ? 'expires_at'`).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatal("maintenance audit facts missing", auditCount, err)
	}

	if _, err := db.Exec(`
INSERT INTO monitor_alert_incidents(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at,closed_at,close_reason)
SELECT id,8101,'fixture','fixture','cpu',1,90,80,0,'closed',now(),now(),'policy_changed' FROM generate_series(8201,8205) AS id;
INSERT INTO monitor_alert_events(id,incident_id,host_id,host_name,agent_id,kind,phase,reason,threshold,recovery_threshold,hold_seconds,rule_version,occurred_at)
SELECT id,id,8101,'fixture','fixture','cpu','firing','threshold_exceeded',90,80,0,1,now() FROM generate_series(8201,8205) AS id;
INSERT INTO alert_webhook_deliveries(event_id,config_version,payload,status,created_at)
SELECT id,1,decode('01','hex'),'pending',TIMESTAMPTZ '2026-12-01 00:00:00.123456Z' +
       CASE id WHEN 8201 THEN INTERVAL '-1 second' WHEN 8205 THEN INTERVAL '1 second' ELSE INTERVAL '0 seconds' END
FROM generate_series(8201,8205) AS id`); err != nil {
		t.Fatal(err)
	}
	const path = "/api/alerts/deliveries"
	read := func(query string, want ...idgen.ID) alertnotify.DeliveryPage {
		t.Helper()
		var page alertnotify.DeliveryPage
		if err := json.Unmarshal(request(adminToken, "GET", path+query, "", "", 200), &page); err != nil {
			t.Fatal(err)
		}
		ids := make([]idgen.ID, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.EventID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("delivery IDs = %v, want %v", ids, want)
		}
		return page
	}
	read("", 8205, 8204, 8203, 8202, 8201)
	request(readerToken, "GET", path+"?cursor=invalid", "", "", 403)
	for _, invalid := range []string{"?limit=0", "?limit=101", "?cursor=%25", "?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("2026-12-01T00:00:00Z|0"))} {
		request(adminToken, "GET", path+invalid, "", "", 400)
	}
	first := read("?limit=2", 8205, 8204)
	if first.NextCursor == "" {
		t.Fatal("missing first continuation cursor")
	}
	// A delivery retry changes its public update time without changing the keyset.
	if _, err := db.Exec(`UPDATE alert_webhook_deliveries SET attempts=1,updated_at=now()+INTERVAL '1 hour' WHERE event_id=8203`); err != nil {
		t.Fatal(err)
	}
	second := read("?limit=2&cursor="+url.QueryEscape(first.NextCursor), 8203, 8202)
	if second.NextCursor == "" || second.NextCursor == first.NextCursor || second.Items[0].Attempts != 1 {
		t.Fatal("retry or pagination did not preserve the expected boundary")
	}
	last := read("?limit=2&cursor="+url.QueryEscape(second.NextCursor), 8201)
	if last.NextCursor != "" {
		t.Fatal("last page returned another cursor")
	}

	// Active host IDs are independent of event pagination and require a current
	// deployment and grant. Several incidents on a host still yield one ID.
	if _, err := db.Exec(`
INSERT INTO hosts(id,name) VALUES (8103,'undeployed'),(8104,'recovered'),(8105,'removed');
UPDATE hosts SET removed_at=now() WHERE id=8105;
INSERT INTO agents(id,host_id,credential_hash) VALUES
  ('host-a',8101,'a'),('host-b',8102,'b'),('host-d',8104,'d'),('host-e',8105,'e');
INSERT INTO monitor_alert_incidents(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at,closed_at,close_reason) VALUES
  (8301,8101,'visible','host-a','cpu',1,90,80,0,'active',now(),NULL,NULL),
  (8302,8101,'visible','host-a','memory',1,90,80,0,'active',now(),NULL,NULL),
  (8303,8102,'hidden','host-b','cpu',1,90,80,0,'active',now(),NULL,NULL),
  (8304,8103,'undeployed','previous-agent','cpu',1,90,80,0,'active',now(),NULL,NULL),
  (8305,8104,'recovered','host-d','cpu',1,90,80,0,'recovered',now(),now(),'recovered'),
  (8306,8105,'removed','host-e','cpu',1,90,80,0,'active',now(),NULL,NULL)
`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO host_grants(user_id,host_id) VALUES($1,8101),($1,8103),($1,8104)`, reader.ID); err != nil {
		t.Fatal(err)
	}
	const activePath = "/api/alerts/active-hosts"
	request("", "GET", activePath, "", "", 401)
	assertActive := func(token string, want ...idgen.ID) {
		t.Helper()
		var hosts []idgen.ID
		if err := json.Unmarshal(request(token, "GET", activePath, "", "", 200), &hosts); err != nil {
			t.Fatal(err)
		}
		if hosts == nil || !slices.Equal(hosts, want) {
			t.Fatalf("active host IDs = %v, want %v", hosts, want)
		}
	}
	assertActive(adminToken, 8101, 8102)
	assertActive(readerToken, 8101)
	if _, err := db.Exec(`DELETE FROM host_grants WHERE user_id=$1 AND host_id=8101`, reader.ID); err != nil {
		t.Fatal(err)
	}
	assertActive(readerToken)
}
