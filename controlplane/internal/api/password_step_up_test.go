package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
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
