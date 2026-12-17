package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

func TestAgentUpdateAdminAPI(t *testing.T) {
	ctx := t.Context()
	db := terminalTestDB(t)
	ids, err := idgen.New(983)
	if err != nil {
		t.Fatal(err)
	}
	users := auth.NewService(db, time.Hour, 4, ids)
	login := func(role string) string {
		t.Helper()
		user, password, err := users.CreateUserWithRole(ctx, "updates-"+role, role)
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := users.Authenticate(ctx, user.Username, password)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	admin, member := login("admin"), login("user")
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	enroll := enrollment.NewService(db, time.Hour, ca, ids)
	host, token, _, err := enroll.AddHost(ctx, "offline-updates")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := enroll.Enroll(ctx, token, enrollment.EnrollReported{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		auth: users, authz: authz.NewService(db, users, ids), enrollment: enroll,
		hub: agentapi.NewHub(), installer: &agentinstall.Service{},
	}
	s.hub.StartUpdates(ctx, db, users, s.installer)
	router := gin.New()
	s.registerAgentEnrollmentRoutes(router.Group("/api", s.RequireAuth()))

	const origin = "https://panel.test"
	request := func(method, path, session, from, body string, want int) map[string]any {
		t.Helper()
		url := fmt.Sprintf("%s/api/hosts/%d/%s", origin, host.ID, path)
		r := httptest.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
		r.Header.Set("Origin", from)
		r.Header.Set("Content-Type", "application/json")
		if session != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		var result map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	const settings, updates = "agent-auto-update", "agent-updates"
	const disable, enable = `{"enabled":false}`, `{"enabled":true}`
	agent := identity.Agent.ID
	taskID := uuid.NewString()
	resolve := updates + "/" + taskID + "/resolve"
	ack := fmt.Sprintf(`{"agent_id":%q,"confirm_unresolved":true}`, agent)
	start := fmt.Sprintf(`{"agent_id":%q,"from_version":"v1.0.0","to_version":"v1.1.0","sha256":%q,"confirm_interrupt":true}`, agent, strings.Repeat("a", 64))
	for _, endpoint := range []struct{ method, path, body string }{
		{"PUT", settings, disable}, {"POST", updates, start}, {"POST", resolve, ack},
	} {
		request(endpoint.method, endpoint.path, "", origin, endpoint.body, 401)
		request(endpoint.method, endpoint.path, member, origin, endpoint.body, 403)
		request(endpoint.method, endpoint.path, admin, "https://other.test", endpoint.body, 403)
		request(endpoint.method, endpoint.path, admin, origin, "{}", 400)
	}
	request("PUT", settings, admin, origin, `{"enabled":false,"unexpected":42}`, 400)
	request("POST", updates, admin, origin, strings.Replace(start, "true", "false", 1), 400)
	request("POST", updates, admin, origin, start, 409)
	status := func() map[string]any {
		t.Helper()
		return request("GET", "agent-enrollment", admin, origin, "", 200)
	}
	if got := status(); got["auto_update_enabled"] != true || got["remote_update_state"] != "offline" || got["update_task"] != nil {
		t.Fatalf("unexpected initial status or rejected request changed state: %v", got)
	}

	seedTask := func(id, state string) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO agent_update_tasks
(id,host_id,agent_id,from_version,to_version,source_commit,source_sha256,install_method,target_commit,arch,sha256,binary_sha256,size_bytes,binary_size,status,due_at)
VALUES($1,$2,$3,'v1.0.0','v1.1.0',repeat('c',40),repeat('d',64),'linux-systemd',repeat('a',40),'amd64',repeat('a',64),repeat('b',64),123,456,$4,now()+interval '1 hour')`, id, host.ID, agent, state)
		if err != nil {
			t.Fatal(err)
		}
	}
	seedTask(uuid.NewString(), "waiting_idle")
	if got := request("PUT", settings, admin, origin, disable, 200); got["auto_update_enabled"] != false {
		t.Fatal("disable response", got)
	}
	got := status()
	task, ok := got["update_task"].(map[string]any)
	if !ok || got["auto_update_enabled"] != false || task["status"] != "cancelled" || task["reason"] != "disabled" {
		t.Fatal("turning off automatic updates must cancel a waiting task", got)
	}

	seedTask(taskID, "reconciling")
	request("POST", resolve, admin, origin, strings.Replace(ack, agent, uuid.NewString(), 1), 404)
	request("POST", resolve, admin, origin, strings.Replace(ack, "true", "false", 1), 400)
	request("POST", resolve, member, origin, ack, 403)
	if result := request("POST", resolve, admin, origin, ack, 200); result["id"] != taskID || result["status"] != "failed" || result["reason"] != "unconfirmed" {
		t.Fatal("resolution should close only the exact unconfirmed task", result)
	}
	request("POST", resolve, admin, origin, ack, 404)
	var toggles, resolutions int
	if err := db.QueryRowContext(ctx, `SELECT
 count(*) FILTER (WHERE action='agent.auto_update' AND detail->>'change_kind'='disabled'),
 count(*) FILTER (WHERE action='agent.update' AND detail->>'change_kind'='resolved' AND detail->>'outcome'='unknown')
 FROM audit_logs`).Scan(&toggles, &resolutions); err != nil || toggles != 1 || resolutions != 1 {
		t.Fatalf("audit events: toggles=%d resolutions=%d err=%v", toggles, resolutions, err)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE audit_logs RENAME TO audit_logs_unavailable"); err != nil {
		t.Fatal(err)
	}
	request("PUT", settings, admin, origin, enable, 503)
	if status()["auto_update_enabled"] != false {
		t.Fatal("unaudited preference change persisted")
	}
}

func TestAgentUpdateRejectionResponses(t *testing.T) {
	err := fmt.Errorf("gateway: %w", agentapi.ErrAgentUpdating)
	for name, handle := range map[string]func(*gin.Context){
		"ssh-probe":  func(c *gin.Context) { sshError(c, err) },
		"ssh-status": func(c *gin.Context) { sshStatusError(c, 403, "ssh_status_open_failed", "", err) },
		"ai":         func(c *gin.Context) { aiError(c, err) },
		"database":   func(c *gin.Context) { databaseError(c, err) },
		"file":       func(c *gin.Context) { fileError(c, err) },
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/", nil)
			handle(c)
			var body map[string]string
			if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["code"] != "agent_updating" || body["error"] != agentapi.ErrAgentUpdating.Error() {
				t.Fatalf("unexpected response %d %s", w.Code, w.Body.String())
			}
		})
	}
	r := gin.New()
	r.GET("/files/download", func(c *gin.Context) { fileError(c, err) })
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/files/download", nil)
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != agentapi.ErrAgentUpdating.Error() {
		t.Fatalf("download response %d %s", w.Code, w.Body.String())
	}
}
