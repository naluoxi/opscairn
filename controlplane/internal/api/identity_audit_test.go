package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/authtest"
)

func TestLoginLogoutAuditAtomicity(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(971)
	service := auth.NewService(db, time.Hour, 4, ids)
	user, password, err := service.CreateUserWithRole(ctx, "identity-user", "user")
	if err != nil {
		t.Fatal("create identity user", err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), service, authz.NewService(db, service, ids), false, time.Hour, false).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	request := func(path, secret string, cookie *http.Cookie, expected int) *http.Response {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"username": user.Username, "password": secret})
		req, _ := http.NewRequest("POST", server.URL+path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != expected {
			t.Fatalf("%s status=%d want=%d", path, response.StatusCode, expected)
		}
		return response
	}
	login := request("/api/auth/login", password, nil, 200)
	if len(login.Cookies()) == 0 {
		t.Fatal("successful login has no session")
	}
	cookie := login.Cookies()[0]
	request("/api/auth/login", "wrong-password-not-for-audit", nil, 401)
	var actorType, outcome string
	if err := db.QueryRow(`SELECT detail->>'actor_type',detail->>'outcome' FROM audit_logs WHERE action='auth.login.failed'`).Scan(&actorType, &outcome); err != nil || actorType != "unknown" || outcome != "failed" {
		t.Fatalf("unverified login identity mislabeled: %q %q %v", actorType, outcome, err)
	}
	if _, err := db.Exec(`CREATE FUNCTION reject_identity_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.action IN ('auth.login','auth.logout') THEN RAISE EXCEPTION 'reject identity success'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_identity_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_identity_audit()`); err != nil {
		t.Fatal(err)
	}
	failedLogin := request("/api/auth/login", password, nil, 503)
	if len(failedLogin.Cookies()) != 0 {
		t.Fatal("failed audited login exposed a session cookie")
	}
	var sessions int
	if err := db.QueryRow("SELECT count(*) FROM sessions WHERE user_id=$1 AND revoked_at IS NULL", user.ID).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("unaudited session was committed: count=%d err=%v", sessions, err)
	}
	request("/api/auth/logout", "", cookie, 503)
	if _, err := service.ResolveSession(ctx, cookie.Value); err != nil {
		t.Fatal("logout audit failure did not roll back session revocation")
	}
	var failures int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='auth.logout.failed' AND detail->>'reason_code'='audit_unavailable'`).Scan(&failures); err != nil || failures != 1 {
		t.Fatalf("failure audit did not survive rollback: %d %v", failures, err)
	}
	if _, err := db.Exec("DROP TRIGGER reject_identity_audit ON audit_logs; DROP FUNCTION reject_identity_audit()"); err != nil {
		t.Fatal(err)
	}
	request("/api/auth/logout", "", cookie, 200)
	if _, err := service.ResolveSession(ctx, cookie.Value); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal("logout failed to revoke the actual session")
	}
	request("/api/auth/logout", "", cookie, 200)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='auth.logout' AND actor=$1 AND detail->>'actor_id'=$2`, user.Username, fmt.Sprint(user.ID)).Scan(&count); err != nil || count != 1 {
		t.Fatalf("logout audit missing or duplicated: %d %v", count, err)
	}
	var all string
	if err := db.QueryRow("SELECT COALESCE(string_agg(detail::text,''),'') FROM audit_logs").Scan(&all); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{password, cookie.Value, secrets.Hash(cookie.Value), "wrong-password-not-for-audit"} {
		if strings.Contains(all, secret) {
			t.Fatal("identity audit leaked secret material")
		}
	}
}

func TestPasswordResetFailureAuditSurvivesRollback(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(972)
	service := auth.NewService(db, time.Hour, 4, ids)
	admin, adminPassword, err := service.CreateUserWithRole(ctx, "reset-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := service.CreateUserWithRole(ctx, "reset-user", "user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := service.Authenticate(ctx, user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	var before string
	if err := db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE FUNCTION reject_reset_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.action='user.password.reset' THEN RAISE EXCEPTION 'reject reset success'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_reset_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_reset_audit()`); err != nil {
		t.Fatal(err)
	}
	manager := authz.NewService(db, service, ids)
	const replacement = "replacement-password-identity-test"
	adminSession, ticket := authtest.PasswordResetTicket(t, service, admin, adminPassword, user.ID, replacement)
	if err := manager.ResetPassword(ctx, admin, adminSession, user.ID, replacement, ticket); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("password reset ignored failed success audit")
	}
	var after string
	if err := db.QueryRow("SELECT password_hash FROM users WHERE id=$1", user.ID).Scan(&after); err != nil || after != before {
		t.Fatal("failed reset changed stored password")
	}
	if _, err := service.ResolveSession(ctx, token); err != nil {
		t.Fatal("failed reset revoked an existing session")
	}
	var outcome, reason string
	if err := db.QueryRow(`SELECT detail->>'outcome',detail->>'reason_code' FROM audit_logs WHERE action='user.password.reset.failed'`).Scan(&outcome, &reason); err != nil || outcome != "failed" || reason != "audit_unavailable" {
		t.Fatalf("rollback failure audit: %q %q %v", outcome, reason, err)
	}
	if err := manager.ResetPassword(ctx, user, token, admin.ID, replacement, ""); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user reset was not denied")
	}
	var denied int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='user.password.reset.failed' AND detail->>'outcome'='denied' AND detail->>'actor_id'=$1`, fmt.Sprint(user.ID)).Scan(&denied); err != nil || denied != 1 {
		t.Fatal("reset denial audit missing")
	}
	var all string
	_ = db.QueryRow("SELECT string_agg(detail::text,'') FROM audit_logs").Scan(&all)
	for _, secret := range []string{replacement, password, before, token, ticket, adminSession, adminPassword} {
		if strings.Contains(all, secret) {
			t.Fatal("reset audit leaked secret material")
		}
	}
	if _, err := db.Exec("DROP TRIGGER reject_reset_audit ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	if err := manager.ResetPassword(ctx, admin, adminSession, user.ID, replacement, ticket); err != nil {
		t.Fatal("rolled-back reset consumed its receipt", err)
	}
}

func TestEnrollmentAuditCommittedStages(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(973)
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	service := enrollment.NewService(db, time.Hour, ca, ids)
	host, token, _, err := service.AddHost(ctx, "enrollment-audit-success")
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Enroll(ctx, token, enrollment.EnrollReported{OS: "linux", Arch: "amd64", Hostname: "untrusted-client-name"})
	if err != nil {
		t.Fatal(err)
	}
	var consumed, issued int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='agent.enrollment_token.consumed' AND detail->>'host_id'=$1`, fmt.Sprint(host.ID)).Scan(&consumed); err != nil || consumed != 1 {
		t.Fatal("committed token consumption missing")
	}
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='pki.client_certificate.issued' AND target=$1 AND detail->>'public_fingerprint'<>''`, result.Agent.ID).Scan(&issued); err != nil || issued != 1 {
		t.Fatal("certificate issuance not independently recorded")
	}
	if _, err := service.Enroll(ctx, token, enrollment.EnrollReported{}); !errors.Is(err, enrollment.ErrTokenInvalid) {
		t.Fatal("consumed token could be replayed")
	}
	broken := enrollment.NewService(db, time.Hour, nil, ids)
	failedHost, failedToken, _, err := broken.AddHost(ctx, "enrollment-audit-cert-failure")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broken.Enroll(ctx, failedToken, enrollment.EnrollReported{OS: "linux", Arch: "amd64"}); err == nil {
		t.Fatal("unavailable issuer reported enrollment success")
	}
	var used bool
	if err := db.QueryRow("SELECT used_at IS NOT NULL FROM enrollment_tokens WHERE host_id=$1", failedHost.ID).Scan(&used); err != nil || !used {
		t.Fatal("certificate failure hid committed token consumption")
	}
	var agents, failures int
	_ = db.QueryRow("SELECT count(*) FROM agents WHERE host_id=$1", failedHost.ID).Scan(&agents)
	_ = db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='pki.client_certificate.failed' AND detail->>'host_id'=$1 AND detail->>'reason_code'='certificate_issue_failed'`, fmt.Sprint(failedHost.ID)).Scan(&failures)
	if agents != 1 || failures != 1 {
		t.Fatalf("postcommit certificate failure facts missing: agents=%d failures=%d", agents, failures)
	}
	if _, err := broken.Enroll(ctx, failedToken, enrollment.EnrollReported{}); !errors.Is(err, enrollment.ErrTokenInvalid) {
		t.Fatal("certificate failure allowed consumed token retry")
	}
	var all string
	_ = db.QueryRow("SELECT string_agg(detail::text,'') FROM audit_logs").Scan(&all)
	for _, secret := range []string{token, failedToken, result.Credential, result.ClientKey, secrets.Hash(token), secrets.Hash(result.Credential), "untrusted-client-name"} {
		if strings.Contains(all, secret) {
			t.Fatal("enrollment audit leaked credential or untrusted client content")
		}
	}
}
