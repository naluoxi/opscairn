package auth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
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
	key := f.seedLoginPasskey(t, initial.Passkey)
	options, challenge, err := f.svc.BeginPasskeyLogin(ctx, "")
	if err != nil {
		t.Fatal("Passkey did not use imported settings", err)
	}
	response := key.assertion(t, options)
	// Keep the RP ID and the original browser origin valid across the update.
	passkey := initial.Passkey
	passkey.Origins = []string{key.origin, "https://localhost:8443"}
	change := LoginSettingsUpdate{Passkey: &passkey, GitHub: &initial.GitHub, ExpectedVersion: initial.Version, Reauthentication: disable.Reauthentication}
	updated, err := f.svc.UpdateLoginSettings(ctx, admin.ID, session, change)
	if err != nil || !updated.GitHubHasSecret || updated.Version != 2 || !slices.Equal(updated.Passkey.Origins, passkey.Origins) {
		t.Fatal("versioned update did not retain credential", err)
	}
	// The same assertion must pass WebAuthn under the new settings and fail
	// at the application level because the flow belongs to the old version.
	key.requireValidAssertion(t, other, challenge, response, initial, updated)
	if _, token, err := other.FinishPasskeyLogin(ctx, challenge, "", key.request(response)); !errors.Is(err, ErrFactor) || token != "" {
		t.Fatal("expected prior settings version to invalidate Passkey login", err)
	}
	options, challenge, err = f.svc.BeginPasskeyLogin(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	user, token, err := other.FinishPasskeyLogin(ctx, challenge, "", key.request(key.assertion(t, options)))
	if err != nil || user == nil || user.ID != f.user.ID {
		t.Fatal("fresh Passkey login failed", err)
	}
	if resolved, err := f.svc.ResolveSession(ctx, token); err != nil || resolved == nil || resolved.ID != f.user.ID {
		t.Fatal("fresh Passkey session could not be resolved", err)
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

type loginPasskey struct {
	user    account
	private ed25519.PrivateKey
	origin  string
}

const passkeyLoginFlags = protocol.FlagUserPresent | protocol.FlagUserVerified

func (f *securityFixture) seedLoginPasskey(t *testing.T, cfg config.Passkey) *loginPasskey {
	t.Helper()
	f.seedTOTP(t)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cose, err := webauthncbor.Marshal(webauthncose.OKPPublicKeyData{
		PublicKeyData: webauthncose.PublicKeyData{KeyType: int64(webauthncose.OctetKey), Algorithm: int64(webauthncose.AlgEdDSA)},
		Curve:         int64(webauthncose.Ed25519),
		XCoord:        public,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := protocol.URLEncodedBase64("login-settings-test")
	credential := webauthn.Credential{ID: id, PublicKey: cose, Flags: webauthn.NewCredentialFlags(passkeyLoginFlags)}
	raw, err := json.Marshal(credential)
	if err != nil {
		t.Fatal(err)
	}
	user := account{User: *f.user, Credentials: []webauthn.Credential{credential}}
	if err := f.db.QueryRow("SELECT webauthn_handle FROM users WHERE id=$1", user.ID).Scan(&user.Handle); err != nil {
		t.Fatal(err)
	}
	f.execOne(t, `INSERT INTO account_passkeys(id,user_id,name,rp_id,credential)
VALUES($1,$2,'test device',$3,$4)`, id.String(), user.ID, cfg.RPID, string(raw))
	return &loginPasskey{user: user, private: private, origin: cfg.Origins[0]}
}

func (key *loginPasskey) assertion(t *testing.T, options any) []byte {
	t.Helper()
	assertion, ok := options.(*protocol.CredentialAssertion)
	if !ok || assertion == nil || len(assertion.Response.Challenge) == 0 {
		t.Fatal("missing WebAuthn login challenge")
	}
	request := assertion.Response
	client, err := json.Marshal(protocol.CollectedClientData{
		Type: protocol.AssertCeremony, Challenge: request.Challenge.String(), Origin: key.origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(request.RelyingPartyID))
	clientHash := sha256.Sum256(client)
	// Authenticator data contains the RP ID hash, flags and a zero signature counter.
	authData := append(rpHash[:], byte(passkeyLoginFlags), 0, 0, 0, 0)
	id := protocol.URLEncodedBase64(key.user.Credentials[0].ID)
	raw, err := json.Marshal(protocol.CredentialAssertionResponse{
		PublicKeyCredential: protocol.PublicKeyCredential{
			Credential: protocol.Credential{ID: id.String(), Type: "public-key"}, RawID: id,
		},
		AssertionResponse: protocol.AuthenticatorAssertionResponse{
			AuthenticatorResponse: protocol.AuthenticatorResponse{ClientDataJSON: client},
			AuthenticatorData:     authData,
			UserHandle:            key.user.Handle,
			Signature:             ed25519.Sign(key.private, append(authData, clientHash[:]...)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (key *loginPasskey) request(response []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, key.origin+"/api/auth/passkeys/login/finish", bytes.NewReader(response))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", key.origin)
	return r
}

func (key *loginPasskey) requireValidAssertion(t *testing.T, svc *Service, challenge string, response []byte, initial, updated LoginSettings) {
	t.Helper()
	var payload []byte
	if err := svc.db.QueryRow(`SELECT payload FROM auth_flows WHERE id=$1 AND purpose='passkey_login'
AND expires_at>clock_timestamp()`, secrets.Hash(challenge)).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var old passkeyFlow
	if err := json.Unmarshal(payload, &old); err != nil {
		t.Fatal(err)
	}
	if old.ConfigVersion != initial.Version || old.RPID != updated.Passkey.RPID || old.Pending != "" {
		t.Fatal("unexpected pre-update Passkey flow")
	}
	current, err := svc.currentLogin(t.Context(), svc.db, "")
	if err != nil || current.version != updated.Version || current.passkeys == nil {
		t.Fatal("second Panel did not load updated Passkey settings", err)
	}
	if _, _, err := current.passkeys.FinishPasskeyLogin(func(_, _ []byte) (webauthn.User, error) {
		return &key.user, nil
	}, old.WebAuthn, key.request(response)); err != nil {
		t.Fatal("pre-update assertion failed WebAuthn verification", err)
	}
}
