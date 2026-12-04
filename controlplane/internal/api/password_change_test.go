package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/crypto/bcrypt"
)

type selfPasswordFixture struct {
	db     *sql.DB
	auth   *auth.Service
	access *authz.Service
	ids    *idgen.Generator
	server *httptest.Server
}

func newSelfPasswordFixture(t *testing.T) *selfPasswordFixture {
	t.Helper()
	db := terminalTestDB(t)
	ids, err := idgen.New(969)
	if err != nil {
		t.Fatal(err)
	}
	service := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, service, ids)
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), service, access, false, time.Hour, false).Register(router)
	server := httptest.NewServer(router)
	server.Client().Timeout = 10 * time.Second
	t.Cleanup(server.Close)
	return &selfPasswordFixture{db: db, auth: service, access: access, ids: ids, server: server}
}

func (f *selfPasswordFixture) request(t *testing.T, method, path string, body []byte, cookie *http.Cookie, origin string, expected int) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, f.server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	response, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != expected {
		t.Fatalf("%s %s: status=%d want=%d (response withheld)", method, path, response.StatusCode, expected)
	}
	return response, data
}

func (f *selfPasswordFixture) login(t *testing.T, username, password string, expected int) *http.Cookie {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	response, _ := f.request(t, "POST", "/api/auth/login", body, nil, f.server.URL, expected)
	if expected != 200 {
		return nil
	}
	for _, cookie := range response.Cookies() {
		if cookie.Name == sessionCookie && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatal("successful login did not create a session")
	return nil
}

func selfPasswordInput(current, next string) []byte {
	body, _ := json.Marshal(map[string]string{"current_password": current, "new_password": next})
	return body
}

func assertSelfPasswordAuditSafe(t *testing.T, db *sql.DB, sensitive ...string) {
	t.Helper()
	var encoded string
	if err := db.QueryRow("SELECT COALESCE(string_agg(detail::text,''),'') FROM audit_logs").Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	for _, value := range sensitive {
		if value != "" && strings.Contains(encoded, value) {
			t.Fatal("password change audit included password, hash or session token material")
		}
	}
}

func TestSelfPasswordChangeRevokesAllSessionsAndLease(t *testing.T) {
	for _, role := range []string{"user", "admin"} {
		t.Run(role, func(t *testing.T) {
			f := newSelfPasswordFixture(t)
			ctx := context.Background()
			user, old, err := f.auth.CreateUserWithRole(ctx, "changing-user", role)
			if err != nil {
				t.Fatal(err)
			}
			other, otherPassword, err := f.auth.CreateUser(ctx, "unaffected-user")
			if err != nil {
				t.Fatal(err)
			}
			first := f.login(t, user.Username, old, 200)
			second := f.login(t, user.Username, old, 200)
			unrelated := f.login(t, other.Username, otherPassword, 200)
			host := f.ids.NewID()
			if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES($1,'password-change-lease')", host); err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,true)", user.ID, host); err != nil {
				t.Fatal(err)
			}
			lease, release, err := f.access.BeginSession(ctx, user, host, authz.AgentTerminal, first.Value, func(context.Context) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			var before string
			if err := f.db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&before); err != nil {
				t.Fatal(err)
			}
			const replacement = "replacement-password-self-service"
			response, body := f.request(t, "POST", "/api/auth/password", selfPasswordInput(old, replacement), first, f.server.URL, 200)
			if string(body) != `{"ok":true}` {
				t.Fatal("password change did not return only the success fact")
			}
			cleared := false
			for _, cookie := range response.Cookies() {
				if cookie.Name == sessionCookie && cookie.Value == "" && cookie.MaxAge < 0 && cookie.HttpOnly && cookie.Path == "/" {
					cleared = true
				}
			}
			if !cleared || lease.Err() == nil {
				t.Fatal("password change kept the current cookie or active authorization lease")
			}
			var after string
			var active, auditCount int
			if err := f.db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&after); err != nil || after == before || bcrypt.CompareHashAndPassword([]byte(after), []byte(replacement)) != nil {
				t.Fatal("new password was not committed as a bcrypt hash")
			}
			if err := f.db.QueryRow("SELECT count(*) FROM sessions WHERE user_id=$1 AND revoked_at IS NULL", user.ID).Scan(&active); err != nil || active != 0 {
				t.Fatal("password change left an existing login session active")
			}
			if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='user.password.change' AND target=$1 AND detail->>'actor_id'=$1 AND detail->>'outcome'='succeeded'`, fmt.Sprint(user.ID)).Scan(&auditCount); err != nil || auditCount != 1 {
				t.Fatal("atomic password change success audit missing")
			}
			f.request(t, "GET", "/api/auth/me", nil, first, "", 401)
			f.request(t, "GET", "/api/auth/me", nil, second, "", 401)
			f.request(t, "GET", "/api/auth/me", nil, unrelated, "", 200)
			f.login(t, user.Username, old, 401)
			f.login(t, user.Username, replacement, 200)
			assertSelfPasswordAuditSafe(t, f.db, old, replacement, before, after, first.Value, second.Value, secrets.Hash(first.Value), secrets.Hash(second.Value))
		})
	}
}

func TestSelfPasswordChangeRejectsInvalidRequestsAndUsesUTF8Bytes(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := context.Background()
	user, old, err := f.auth.CreateUser(ctx, "password-validation")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, user.Username, old, 200)
	const next = "unchanged-on-invalid-request"
	var before string
	if err := f.db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	wrong := "wrong-current-password-no-audit"
	_, failure := f.request(t, "POST", "/api/auth/password", selfPasswordInput(wrong, next), cookie, f.server.URL, 400)
	var detail struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(failure, &detail) != nil || detail.Code != "current_password_invalid" {
		t.Fatal("incorrect current password did not use the stable error code")
	}
	for name, body := range map[string][]byte{
		"below_minimum_bytes": selfPasswordInput(old, strings.Repeat("a", 11)),
		"above_maximum_bytes": selfPasswordInput(old, strings.Repeat("界", 25)),
		"unknown_target":      []byte(`{"current_password":"not-used","new_password":"not-used-either","user_id":"123"}`),
		"trailing_value":      append(selfPasswordInput(old, next), []byte(` {}`)...),
		"oversized_body":      selfPasswordInput(strings.Repeat("a", 17*1024), next),
	} {
		t.Run(name, func(t *testing.T) {
			_, result := f.request(t, "POST", "/api/auth/password", body, cookie, f.server.URL, 400)
			if json.Unmarshal(result, &detail) != nil || detail.Code != "invalid_password_change" {
				t.Fatal("invalid request did not use the stable validation error code")
			}
		})
	}
	f.request(t, "POST", "/api/auth/password", selfPasswordInput(old, next), cookie, "https://untrusted.invalid", 403)
	f.request(t, "POST", "/api/auth/password", selfPasswordInput(old, next), nil, f.server.URL, 401)
	var unchanged string
	if err := f.db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&unchanged); err != nil || unchanged != before {
		t.Fatal("a rejected request changed the password")
	}
	f.request(t, "GET", "/api/auth/me", nil, cookie, "", 200)
	minimum := strings.Repeat("界", 4)
	f.request(t, "POST", "/api/auth/password", selfPasswordInput(old, minimum), cookie, f.server.URL, 200)
	cookie = f.login(t, user.Username, minimum, 200)
	maximum := strings.Repeat("界", 24)
	f.request(t, "POST", "/api/auth/password", selfPasswordInput(minimum, maximum), cookie, f.server.URL, 200)
	f.login(t, user.Username, maximum, 200)
	assertSelfPasswordAuditSafe(t, f.db, old, next, wrong, before, minimum, maximum)
}

func TestSelfPasswordChangeAuditFailureRollsBack(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := context.Background()
	user, old, err := f.auth.CreateUser(ctx, "password-rollback")
	if err != nil {
		t.Fatal(err)
	}
	first := f.login(t, user.Username, old, 200)
	second := f.login(t, user.Username, old, 200)
	var before string
	if err := f.db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`CREATE FUNCTION reject_self_password_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.action='user.password.change' THEN RAISE EXCEPTION 'reject password change audit'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_self_password_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_self_password_audit()`); err != nil {
		t.Fatal(err)
	}
	const replacement = "replacement-password-must-roll-back"
	response, body := f.request(t, "POST", "/api/auth/password", selfPasswordInput(old, replacement), first, f.server.URL, 503)
	var result struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &result) != nil || result.Code != "audit_unavailable" || len(response.Cookies()) != 0 {
		t.Fatal("failed password change did not preserve the current browser session")
	}
	var after string
	if err := f.db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&after); err != nil || after != before {
		t.Fatal("audit failure committed a password change")
	}
	f.request(t, "GET", "/api/auth/me", nil, first, "", 200)
	f.request(t, "GET", "/api/auth/me", nil, second, "", 200)
	var failures, successes int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='user.password.change.failed' AND target=$1 AND detail->>'reason_code'='audit_unavailable' AND detail->>'outcome'='failed'`, fmt.Sprint(user.ID)).Scan(&failures); err != nil || failures != 1 {
		t.Fatal("password change failure audit did not survive rollback")
	}
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='user.password.change'").Scan(&successes); err != nil || successes != 0 {
		t.Fatal("audit failure retained a success record")
	}
	assertSelfPasswordAuditSafe(t, f.db, old, replacement, before, first.Value, second.Value)
}

func TestSelfPasswordChangeRejectsDevelopmentBypass(t *testing.T) {
	router := gin.New()
	NewServer(nil, time.Minute, agentapi.NewHub(), nil, authz.AllowAll{}, true, time.Hour, false).Register(router)
	request := httptest.NewRequest("POST", "/api/auth/password", bytes.NewReader(selfPasswordInput("not-a-local-password", "must-not-be-created")))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 403 {
		t.Fatalf("development identity admitted a password mutation: status=%d", response.Code)
	}
}
