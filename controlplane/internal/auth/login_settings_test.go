package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func TestLoginSettingsImportAndHotUpdates(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	startup := config.Default().Auth
	startup.CookieSecure = true
	legacy := f.svc.security
	secret := secrets.RandomHex(24)
	legacy.GitHub = config.GitHub{
		Enabled: true, ClientID: "fixture-client", ClientSecret: secret,
		CallbackURL: "https://localhost:5173/api/auth/github/callback",
	}

	failing := legacy
	failing.Passkey.Origins = []string{"http://localhost:5173"}
	if err := f.svc.InitializeLoginSettings(ctx, startup, f.svc.vault, func() (config.Auth, error) { return failing, nil }); !errors.Is(err, ErrLoginSettingsInvalid) {
		t.Fatal("invalid legacy settings must fail before initialization")
	}
	var rows int
	if err := f.db.QueryRow("SELECT count(*) FROM auth_login_settings").Scan(&rows); err != nil || rows != 0 {
		t.Fatal("failed import retained a settings row", err)
	}

	var calls atomic.Int32
	readLegacy := func() (config.Auth, error) {
		calls.Add(1)
		return legacy, nil
	}
	vault := f.svc.vault
	other := NewService(f.db, time.Hour, 4, f.svc.ids)
	var concurrent sync.WaitGroup
	for _, service := range []*Service{f.svc, other} {
		concurrent.Go(func() {
			if err := service.InitializeLoginSettings(ctx, startup, vault, readLegacy); err != nil {
				t.Error("concurrent initialization:", err)
			}
		})
	}
	concurrent.Wait()
	if calls.Load() != 1 {
		t.Fatal("legacy source was not read exactly once")
	}

	admin, password, err := f.svc.CreateUserWithRole(ctx, "login-settings-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := f.svc.Authenticate(ctx, admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := f.svc.GetLoginSettings(ctx, admin.ID)
	if err != nil || !initial.Passkey.Enabled || !initial.GitHub.Enabled || !initial.GitHubHasSecret || initial.Version != 1 {
		t.Fatal("import missed enabled providers", err)
	}
	public, _ := json.Marshal(initial)
	var cipher, value []byte
	if err := f.db.QueryRow("SELECT github_secret,value FROM auth_login_settings WHERE singleton").Scan(&cipher, &value); err != nil {
		t.Fatal(err)
	}
	cleartext, err := f.svc.vault.Open(githubSettingsAAD, cipher)
	defer clear(cleartext)
	if err != nil || string(cleartext) != secret || bytes.Contains(value, []byte(secret)) || bytes.Contains(cipher, []byte(secret)) || bytes.Contains(public, []byte(secret)) {
		t.Fatal("credential encryption or public projection failed")
	}

	if _, err := f.svc.GetLoginSettings(ctx, f.user.ID); !errors.Is(err, ErrLoginSettingsDenied) {
		t.Fatal("member can read administrator settings")
	}
	remove := ""
	disable := LoginSettingsUpdate{Passkey: &config.Passkey{}, GitHub: &config.GitHub{}, GitHubSecret: &remove, ExpectedVersion: initial.Version}
	if _, err := f.svc.UpdateLoginSettings(ctx, f.user.ID, f.session, disable); !errors.Is(err, ErrLoginSettingsDenied) {
		t.Fatal("member can modify settings")
	}
	if _, err := f.svc.UpdateLoginSettings(ctx, admin.ID, session, disable); !errors.Is(err, ErrStepUpRequired) {
		t.Fatal("administrator could change settings without reauthentication")
	}
	disable.Password = password
	_, challenge, err := f.svc.BeginPasskeyLogin(ctx, "")
	if err != nil {
		t.Fatal("Passkey did not use imported settings", err)
	}
	passkey := initial.Passkey
	passkey.Origins = []string{"https://localhost:8443"}
	change := LoginSettingsUpdate{Passkey: &passkey, GitHub: &initial.GitHub, ExpectedVersion: initial.Version, Reauthentication: disable.Reauthentication}
	updated, err := f.svc.UpdateLoginSettings(ctx, admin.ID, session, change)
	if err != nil || !updated.GitHubHasSecret || updated.Version != 2 || updated.Passkey.Origins[0] != passkey.Origins[0] {
		t.Fatal("versioned update did not retain credential", err)
	}
	if _, _, err := other.FinishPasskeyLogin(ctx, challenge, "", httptest.NewRequest("POST", "/", nil)); !errors.Is(err, ErrFactor) {
		t.Fatal("a prior configuration's Passkey challenge was accepted", err)
	}
	if _, err := other.UpdateLoginSettings(ctx, admin.ID, session, disable); !errors.Is(err, ErrLoginSettingsConflict) {
		t.Fatal("stale revision could overwrite settings")
	}
	disable.ExpectedVersion = updated.Version
	if _, err := f.db.Exec(`CREATE FUNCTION reject_login_settings_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'fixture audit unavailable'; END $$;
CREATE TRIGGER reject_login_settings_audit BEFORE INSERT ON audit_logs FOR EACH ROW
WHEN (NEW.action = 'auth.login_settings.update') EXECUTE FUNCTION reject_login_settings_audit()`); err != nil {
		t.Fatal(err)
	}
	if _, err := other.UpdateLoginSettings(ctx, admin.ID, session, disable); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatal("update was not rolled back on audit failure", err)
	}
	unchanged, err := f.svc.GetLoginSettings(ctx, admin.ID)
	if err != nil || unchanged.Version != updated.Version || !unchanged.GitHubHasSecret || !unchanged.Passkey.Enabled {
		t.Fatal("failed update changed persisted settings", err)
	}
	if _, err := f.db.Exec("DROP TRIGGER reject_login_settings_audit ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	disabled, err := other.UpdateLoginSettings(ctx, admin.ID, session, disable)
	if err != nil || disabled.Passkey.Enabled || disabled.GitHub.Enabled || disabled.GitHubHasSecret || disabled.Version != 3 {
		t.Fatal("explicit provider disable or credential removal failed", err)
	}
	for _, service := range []*Service{f.svc, other} {
		options, err := service.LoginOptions(ctx)
		if err != nil || options["passkey"] || options["github"] {
			t.Fatal("database change did not reach another replica", err)
		}
	}
	restarted := NewService(f.db, time.Hour, 4, f.svc.ids)
	if err := restarted.InitializeLoginSettings(ctx, startup, f.svc.vault, func() (config.Auth, error) {
		return config.Auth{}, errors.New("legacy configuration must not be read")
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := restarted.Authenticate(ctx, admin.Username, password); err != nil {
		t.Fatal("existing password did not survive settings update/restart", err)
	}
	var auditCount int
	var auditText string
	if err := f.db.QueryRow("SELECT count(*),string_agg(detail::text,'') FROM audit_logs WHERE target='auth.login_settings'").Scan(&auditCount, &auditText); err != nil || auditCount != 3 || strings.Contains(auditText, secret) || strings.Contains(auditText, password) {
		t.Fatal("expected versioned, secret-free initialization and update events", err)
	}
}
