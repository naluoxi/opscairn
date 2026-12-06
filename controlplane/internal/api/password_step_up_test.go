package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/pquerna/otp/totp"
)

func (f *selfPasswordFixture) loginWithTOTP(t *testing.T, user *auth.User, current string) (*http.Cookie, string) {
	t.Helper()
	ctx := t.Context()
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default().Auth
	cfg.CookieSecure = true
	if err := f.auth.ConfigureSecurity(cfg, vault); err != nil {
		t.Fatal(err)
	}
	first := f.login(t, user.Username, current, 200)
	setup, flow, err := f.auth.BeginTOTP(ctx, user.ID, first.Value, auth.Reauthentication{Password: current})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.auth.FinishTOTP(ctx, user.ID, first.Value, flow, passwordTestOTP(t, setup.Secret, -30*time.Second)); err != nil {
		t.Fatal(err)
	}
	_, pending, err := f.auth.Authenticate(ctx, user.Username, current)
	if !errors.Is(err, auth.ErrSecondFactor) {
		t.Fatal(err)
	}
	_, session, err := f.auth.FinishOTPLogin(ctx, pending, passwordTestOTP(t, setup.Secret, 0))
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: session}, setup.Secret
}

func passwordTestOTP(t *testing.T, secret string, offset time.Duration) string {
	t.Helper()
	value, err := totp.GenerateCode(secret, time.Now().Add(offset))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestPasswordChangeRequiresCurrentPasswordAndScopedMFA(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := t.Context()
	user, current, err := f.auth.CreateUser(ctx, "password-step-up")
	if err != nil {
		t.Fatal(err)
	}
	cookie, secret := f.loginWithTOTP(t, user, current)
	replacement := "replacement-local-password"
	_, raw := f.request(t, "POST", "/api/auth/password", selfPasswordInput(current, replacement), cookie, f.server.URL, 403)
	var challenge struct {
		Code  string
		Scope auth.StepUpScope
	}
	if err := json.Unmarshal(raw, &challenge); err != nil || challenge.Code != "step_up_required" || challenge.Scope.Operation != "password.change" {
		t.Fatal("recent MFA did not trigger a fresh password-change challenge", err)
	}
	verify := func(proof map[string]any, status int) []byte {
		proof["scope"] = challenge.Scope
		input, _ := json.Marshal(proof)
		_, body := f.request(t, "POST", "/api/auth/security/step-up/verify", input, cookie, f.server.URL, status)
		return body
	}
	verify(map[string]any{"password": current}, 400)
	var verified auth.Reauthentication
	if err := json.Unmarshal(verify(map[string]any{"otp": passwordTestOTP(t, secret, 30*time.Second)}, 200), &verified); err != nil || verified.Ticket == "" {
		t.Fatal("MFA receipt missing", err)
	}
	update := func(password, next string, status int) {
		body, _ := json.Marshal(map[string]string{"current_password": password, "new_password": next, "ticket": verified.Ticket})
		f.request(t, "POST", "/api/auth/password", body, cookie, f.server.URL, status)
	}
	update("wrong-current", replacement, 400)
	update(current, "another-replacement", 400)
	update(current, replacement, 200)
	if _, err := f.auth.ResolveSession(ctx, cookie.Value); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal("password change retained session", err)
	}
	if _, _, err := f.auth.Authenticate(ctx, user.Username, replacement); !errors.Is(err, auth.ErrSecondFactor) {
		t.Fatal("replacement password was not saved with MFA", err)
	}
	assertSelfPasswordAuditSafe(t, f.db, verified.Ticket, cookie.Value, current, replacement, secret)
}

func TestAdminPasswordResetRequiresFreshScopedVerification(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := t.Context()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "acting-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	other, original, err := f.auth.CreateUserWithRole(ctx, "other-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, memberPassword, err := f.auth.CreateUser(ctx, "member")
	if err != nil {
		t.Fatal(err)
	}
	operator, secret := f.loginWithTOTP(t, admin, password)
	targetSession := f.login(t, other.Username, original, 200)
	memberSession := f.login(t, member.Username, memberPassword, 200)
	pendingScope := auth.PasswordResetScope(targetSession.Value, member.ID, "pending-before-password-reset")
	if _, err := f.auth.VerifyStepUp(ctx, other.ID, targetSession.Value, pendingScope, auth.Reauthentication{Password: original}); err != nil {
		t.Fatal(err)
	}
	reset := func(cookie *http.Cookie, target idgen.ID, replacement, ticket string, want int) []byte {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"password": replacement, "ticket": ticket})
		_, raw := f.request(t, "POST", fmt.Sprintf("/api/users/%d/password", target), body, cookie, f.server.URL, want)
		return raw
	}
	const replacement = "reset-another-admin-password"
	var challenge struct {
		Code  string
		Scope auth.StepUpScope
	}
	raw := reset(operator, other.ID, replacement, "", 403)
	if err := json.Unmarshal(raw, &challenge); err != nil || challenge.Code != "step_up_required" || challenge.Scope.Operation != "user.password.reset" {
		t.Fatal("a fresh MFA login must still challenge an administrator reset", err)
	}
	verify := func(proof auth.Reauthentication, status int) []byte {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"scope": challenge.Scope, "password": proof.Password, "otp": proof.OTP})
		_, raw := f.request(t, "POST", "/api/auth/security/step-up/verify", body, operator, f.server.URL, status)
		return raw
	}
	verify(auth.Reauthentication{Password: password}, 400)
	var verified auth.Reauthentication
	raw = verify(auth.Reauthentication{OTP: passwordTestOTP(t, secret, 30*time.Second)}, 200)
	if err := json.Unmarshal(raw, &verified); err != nil || verified.Ticket == "" {
		t.Fatal("missing reset verification receipt", err)
	}
	reset(operator, admin.ID, replacement, verified.Ticket, 403)
	reset(memberSession, other.ID, replacement, verified.Ticket, 403)
	reset(operator, member.ID, replacement, verified.Ticket, 400)
	reset(operator, other.ID, "changed-after-verification", verified.Ticket, 400)
	reset(targetSession, member.ID, replacement, verified.Ticket, 400)
	if _, err := f.auth.ResolveSession(ctx, targetSession.Value); err != nil {
		t.Fatal("rejected requests affected the target session", err)
	}
	// Two valid submissions share a receipt. Only its first committed write
	// may change the password, revoke target credentials and record success.
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- f.access.ResetPassword(ctx, admin, operator.Value, other.ID, replacement, verified.Ticket)
		}()
	}
	first, second := <-results, <-results
	if !((first == nil && errors.Is(second, auth.ErrFactor)) || (second == nil && errors.Is(first, auth.ErrFactor))) {
		t.Fatal("concurrent reset did not produce one success and one rejected receipt")
	}
	reset(operator, other.ID, replacement, verified.Ticket, 400)
	if _, err := f.auth.ResolveSession(ctx, targetSession.Value); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal("target session survived reset", err)
	}
	if _, err := f.auth.ResolveSession(ctx, operator.Value); err != nil {
		t.Fatal("administrator lost their own session", err)
	}
	var pending, successes int
	if err := f.db.QueryRow("SELECT count(*) FROM auth_flows WHERE user_id=$1", other.ID).Scan(&pending); err != nil || pending != 0 {
		t.Fatal("target's pending verification survived reset", err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='user.password.reset' AND target=$1", fmt.Sprint(other.ID)).Scan(&successes); err != nil || successes != 1 {
		t.Fatal("expected one committed password reset audit", err)
	}
	f.login(t, other.Username, replacement, 200)
	f.login(t, member.Username, memberPassword, 200)
	assertSelfPasswordAuditSafe(t, f.db, password, original, secret, operator.Value, verified.Ticket, replacement)
}
