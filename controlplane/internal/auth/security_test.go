package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

const testSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

type securityFixture struct {
	db                *sql.DB
	svc               *Service
	user              *User
	password, session string
}

func newSecurityFixture(t *testing.T) *securityFixture {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("isolated PostgreSQL required")
		}
		t.Skip("isolated PostgreSQL required")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	root := stdlib.OpenDB(*cfg)
	schema := "account_security_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := root.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close(); root.Exec("DROP SCHEMA " + schema + " CASCADE"); root.Close() })
	if _, err := store.Migrate(context.Background(), db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(932)
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(db, time.Hour, 4, ids)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	conf := config.Default().Auth
	conf.CookieSecure = true
	conf.Passkey = config.Passkey{Enabled: true, RPID: "localhost", Origins: []string{"https://localhost:5173"}}
	if err := s.ConfigureSecurity(conf, vault); err != nil {
		t.Fatal(err)
	}
	u, password, err := s.CreateUser(context.Background(), "security-user")
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := s.Authenticate(context.Background(), u.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	return &securityFixture{db, s, u, password, session}
}

func (f *securityFixture) execOne(t *testing.T, query string, args ...any) {
	t.Helper()
	result, err := f.db.Exec(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("expected one affected row, got %d (%v)", n, err)
	}
}

func (f *securityFixture) seedTOTP(t *testing.T) {
	t.Helper()
	secret := f.svc.vault.Seal(totpAAD(f.user.ID), []byte(testSecret))
	f.execOne(t, `UPDATE users SET totp_secret=$2,totp_last_step=-1,security_version=security_version+1,security_changed_at=clock_timestamp() WHERE id=$1`, f.user.ID, secret)
}

func otpCode(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, at)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestTOTPStandardVectorsAndWindow(t *testing.T) {
	for _, v := range []struct {
		at   int64
		code string
	}{{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"}, {1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"}} {
		at := time.Unix(v.at, 0)
		code, err := totp.GenerateCodeCustom(testSecret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err != nil || code != v.code {
			t.Fatal("RFC 6238 vector mismatch")
		}
		step, err := matchingTOTPStep(testSecret, v.code, at, -1)
		if err != nil {
			t.Fatal("known vector rejected")
		}
		if _, err := matchingTOTPStep(testSecret, v.code, at, step); !errors.Is(err, ErrFactor) {
			t.Fatal("replay accepted")
		}
		if _, err := matchingTOTPStep(testSecret, v.code, at.Add(90*time.Second), -1); !errors.Is(err, ErrFactor) {
			t.Fatal("expired OTP accepted")
		}
		if _, err := matchingTOTPStep(testSecret, "bad", at, -1); !errors.Is(err, ErrFactor) {
			t.Fatal("invalid OTP accepted")
		}
	}
}

func TestTOTPConfirmationAndRestrictedLogin(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	setup, flow, err := f.svc.BeginTOTP(ctx, f.user.ID, f.session, Reauthentication{Password: f.password})
	if err != nil {
		t.Fatal(err)
	}
	var enabled bool
	f.db.QueryRow(`SELECT totp_secret IS NOT NULL FROM users WHERE id=$1`, f.user.ID).Scan(&enabled)
	if enabled {
		t.Fatal("unconfirmed TOTP enabled")
	}
	code := otpCode(t, setup.Secret, time.Now())
	if err := f.svc.FinishTOTP(ctx, f.user.ID, f.session, flow, code); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ResolveSession(ctx, f.session); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("old login survived factor change")
	}
	_, pending, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
	if !errors.Is(err, ErrSecondFactor) {
		t.Fatal("password bypassed second factor")
	}
	var failures int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='auth.login.failed'`).Scan(&failures); err != nil || failures != 0 {
		t.Fatal("successful primary verification incorrectly audited as failed login", err)
	}

	if _, err := f.svc.ResolveSession(ctx, pending); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("pending token became full session")
	}
	if _, _, err := f.svc.FinishOTPLogin(ctx, pending, code); !errors.Is(err, ErrFactor) {
		t.Fatal("enrollment OTP replayed")
	}
	_, pending, err = f.svc.Authenticate(ctx, f.user.Username, f.password)
	if !errors.Is(err, ErrSecondFactor) {
		t.Fatal(err)
	}
	future := otpCode(t, setup.Secret, time.Now().Add(30*time.Second))
	user, token, err := f.svc.FinishOTPLogin(ctx, pending, future)
	if err != nil || user.ID != f.user.ID {
		t.Fatal("valid second factor failed", err)
	}
	if _, err := f.svc.ResolveSession(ctx, token); err != nil {
		t.Fatal("full session missing")
	}
	if _, _, err := f.svc.FinishOTPLogin(ctx, pending, future); !errors.Is(err, ErrFactor) {
		t.Fatal("pending replayed")
	}
}

func TestTOTPCrossPanelConcurrencyExpiryAndReset(t *testing.T) {
	ctx := t.Context()
	begin := func(t *testing.T, f *securityFixture) string {
		t.Helper()
		_, token, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
		if !errors.Is(err, ErrSecondFactor) || token == "" {
			t.Fatal("expected a pending second factor", err)
		}
		return token
	}
	t.Run("concurrent consumption", func(t *testing.T) {
		f := newSecurityFixture(t)
		f.seedTOTP(t)
		other := NewService(f.db, time.Hour, 4, f.svc.ids)
		if err := other.ConfigureSecurity(f.svc.security, f.svc.vault); err != nil {
			t.Fatal(err)
		}
		pending := []string{begin(t, f), begin(t, f)}
		if pending[0] == pending[1] {
			t.Fatal("concurrent logins require distinct pending flows")
		}
		code := otpCode(t, testSecret, time.Now())
		var wg sync.WaitGroup
		start := make(chan struct{})
		outcomes := make(chan error, 2)
		for i, s := range []*Service{f.svc, other} {
			wg.Go(func() {
				<-start
				_, _, err := s.FinishOTPLogin(ctx, pending[i], code)
				outcomes <- err
			})
		}
		close(start)
		wg.Wait()
		close(outcomes)
		successes := 0
		for err := range outcomes {
			if err == nil {
				successes++
			} else if !errors.Is(err, ErrFactor) {
				t.Fatal(err)
			}
		}
		if successes != 1 {
			t.Fatal("OTP consumption was not atomic across Panels")
		}
	})

	checkRejected := func(t *testing.T, f *securityFixture, pending string) {
		t.Helper()
		code := otpCode(t, testSecret, time.Now())
		if _, token, err := f.svc.FinishOTPLogin(ctx, pending, code); !errors.Is(err, ErrFactor) || token != "" {
			t.Fatal("expected stale login to fail without a session", err)
		}
		// The same OTP must still work on a fresh flow for this account.
		user, token, err := f.svc.FinishOTPLogin(ctx, begin(t, f), code)
		if err != nil || user == nil || user.ID != f.user.ID {
			t.Fatal("fresh login failed with the same OTP", err)
		}
		if sessionUser, err := f.svc.ResolveSession(ctx, token); err != nil || sessionUser == nil || sessionUser.ID != f.user.ID {
			t.Fatal("fresh login did not establish a session", err)
		}
	}
	t.Run("expired flow", func(t *testing.T) {
		f := newSecurityFixture(t)
		f.seedTOTP(t)
		pending := begin(t, f)
		f.execOne(t, `UPDATE auth_flows SET expires_at=clock_timestamp()-interval '1 minute'
WHERE id=$1 AND user_id=$2 AND purpose='mfa' AND expires_at>clock_timestamp()`, secrets.Hash(pending), f.user.ID)
		checkRejected(t, f, pending)
	})
	t.Run("password changed", func(t *testing.T) {
		f := newSecurityFixture(t)
		f.seedTOTP(t)
		pending := begin(t, f)
		f.password = secrets.RandomPassword()
		hash, err := f.svc.HashPassword(f.password)
		if err != nil {
			t.Fatal(err)
		}
		f.execOne(t, `UPDATE users SET password_hash=$2 WHERE id=$1`, f.user.ID, string(hash))
		if flow, err := f.svc.pendingFlow(ctx, pending); err != nil || flow == nil || flow.UserID != f.user.ID {
			t.Fatal("expected the original flow to still exist and be unexpired", err)
		}
		checkRejected(t, f, pending)
	})
}

func TestPasskeyTOTPGuardsAndRecovery(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	if _, _, err := f.svc.BeginPasskeyRegistration(ctx, f.user.ID, f.session, "device", Reauthentication{OTP: "123456"}); !errors.Is(err, ErrFactor) {
		t.Fatal("registration without TOTP accepted")
	}
	f.seedTOTP(t)
	code := otpCode(t, testSecret, time.Now())
	_, flow, err := f.svc.BeginPasskeyRegistration(ctx, f.user.ID, f.session, "device", Reauthentication{OTP: code})
	if err != nil {
		t.Fatal(err)
	}
	// An unfinished registration must not survive an independent local reset.
	if err := f.svc.ResetMFA(ctx, f.user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := takeFlow(ctx, f.db, flow, "passkey_register"); !errors.Is(err, ErrFactor) {
		t.Fatal("registration survived reset")
	}
	_, session, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	f.session = session
	f.seedTOTP(t)
	f.db.Exec(`INSERT INTO account_passkeys(id,user_id,name,rp_id,credential) VALUES('fixture',$1,'fixture','localhost','{}')`, f.user.ID)
	if err := f.svc.DisableTOTP(ctx, f.user.ID, f.session, code); !errors.Is(err, ErrPasskeysRemain) {
		t.Fatal("TOTP disabled with remaining Passkey", err)
	}
	if err := f.svc.DeletePasskey(ctx, f.user.ID, f.session, "fixture", Reauthentication{OTP: "wrong"}); !errors.Is(err, ErrFactor) {
		t.Fatal("deletion without TOTP accepted")
	}
	if err := f.svc.DeletePasskey(ctx, f.user.ID, f.session, "fixture", Reauthentication{OTP: code}); err != nil {
		t.Fatal(err)
	}
	var count int
	f.db.QueryRow(`SELECT count(*) FROM account_passkeys WHERE user_id=$1`, f.user.ID).Scan(&count)
	if count != 0 {
		t.Fatal("credential not revoked")
	}
}

func TestAdministratorResetBoundariesAndAuditRollback(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	f.seedTOTP(t)
	admin, password, err := f.svc.CreateUserWithRole(ctx, "security-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := f.svc.Authenticate(ctx, admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := f.svc.CreateUserWithRole(ctx, "security-other-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []idgen.ID{admin.ID, other.ID} {
		if err := f.svc.ResetOtherMFA(ctx, admin.ID, session, target, Reauthentication{Password: password}); !errors.Is(err, ErrSecurityDenied) {
			t.Fatal("admin target reset allowed")
		}
	}
	if err := f.svc.ResetOtherMFA(ctx, f.user.ID, f.session, other.ID, Reauthentication{OTP: otpCode(t, testSecret, time.Now())}); !errors.Is(err, ErrSecurityDenied) {
		t.Fatal("ordinary actor reset allowed")
	}
	f.db.Exec(`INSERT INTO account_github(github_id,user_id,login) VALUES('12345',$1,'kept')`, f.user.ID)
	if err := f.svc.ResetOtherMFA(ctx, admin.ID, session, f.user.ID, Reauthentication{Password: password}); err != nil {
		t.Fatal(err)
	}
	var enabled bool
	var github string
	f.db.QueryRow(`SELECT totp_secret IS NOT NULL FROM users WHERE id=$1`, f.user.ID).Scan(&enabled)
	f.db.QueryRow(`SELECT login FROM account_github WHERE user_id=$1`, f.user.ID).Scan(&github)
	if enabled || github != "kept" {
		t.Fatal("reset changed incorrect identity data")
	}
	// The administrator authenticates their own factor, never the target's.
	adminSecret := "JBSWY3DPEHPK3PXP"
	adminCode := otpCode(t, adminSecret, time.Now())
	targetCode := otpCode(t, testSecret, time.Now())
	if adminCode == targetCode {
		t.Fatal("choose a different isolated admin fixture secret")
	}
	encrypted := f.svc.vault.Seal(totpAAD(admin.ID), []byte(adminSecret))
	if _, err := f.db.Exec(`UPDATE users SET totp_secret=$2,totp_last_step=-1 WHERE id=$1`, admin.ID, encrypted); err != nil {
		t.Fatal(err)
	}
	f.seedTOTP(t)
	if err := f.svc.ResetOtherMFA(ctx, admin.ID, session, f.user.ID, Reauthentication{Password: password}); !errors.Is(err, ErrFactor) {
		t.Fatal("admin password bypassed own TOTP")
	}
	if err := f.svc.ResetOtherMFA(ctx, admin.ID, session, f.user.ID, Reauthentication{OTP: targetCode}); !errors.Is(err, ErrFactor) {
		t.Fatal("target TOTP substituted for actor TOTP")
	}
	if err := f.svc.ResetOtherMFA(ctx, admin.ID, session, f.user.ID, Reauthentication{OTP: adminCode}); err != nil {
		t.Fatal(err)
	}
	f.seedTOTP(t)
	f.db.Exec(`UPDATE users SET totp_last_step=-1 WHERE id=$1`, admin.ID)
	promotion, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := promotion.Exec(`SELECT pg_advisory_xact_lock(140017055)`); err != nil {
		t.Fatal(err)
	}
	if _, err := promotion.Exec(`UPDATE users SET role='admin' WHERE id=$1`, f.user.ID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		result <- f.svc.ResetOtherMFA(ctx, admin.ID, session, f.user.ID, Reauthentication{OTP: adminCode})
	}()
	if err := promotion.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrSecurityDenied) {
		t.Fatal("concurrent target promotion bypassed reset restriction", err)
	}
	f.db.QueryRow(`SELECT totp_secret IS NOT NULL FROM users WHERE id=$1`, f.user.ID).Scan(&enabled)
	if !enabled {
		t.Fatal("promoted administrator lost MFA")
	}
	// A denied audit insert rolls back both factor clearing and revocation.
	f.seedTOTP(t)
	if _, err := f.db.Exec(`CREATE FUNCTION fail_security_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test audit unavailable'; END $$; CREATE TRIGGER fail_security_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION fail_security_audit()`); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ResetMFA(ctx, f.user.ID); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatal("audit failure was bypassed", err)
	}
	f.db.QueryRow(`SELECT totp_secret IS NOT NULL FROM users WHERE id=$1`, f.user.ID).Scan(&enabled)
	if !enabled {
		t.Fatal("reset escaped audit rollback")
	}
}

func TestAdministratorRecentAuthentication(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	if _, err := f.db.Exec("UPDATE users SET role='admin' WHERE id=$1", f.user.ID); err != nil {
		t.Fatal(err)
	}
	target, _, err := f.svc.CreateUser(ctx, "reset-target")
	if err != nil {
		t.Fatal(err)
	}
	reset := func(session string, proof Reauthentication) error {
		return f.svc.ResetOtherMFA(ctx, f.user.ID, session, target.ID, proof)
	}
	if err := reset(f.session, Reauthentication{Password: f.password}); err != nil {
		t.Fatal(err)
	}
	if err := reset(f.session, Reauthentication{}); !errors.Is(err, ErrStepUpRequired) {
		t.Fatal("password confirmation opened a window", err)
	}
	f.seedTOTP(t)
	_, pending, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
	if !errors.Is(err, ErrSecondFactor) {
		t.Fatal(err)
	}
	code := otpCode(t, testSecret, time.Now())
	_, session, err := f.svc.FinishOTPLogin(ctx, pending, code)
	if err != nil {
		t.Fatal(err)
	}
	var verified time.Time
	var method string
	if err := f.db.QueryRow("SELECT strong_auth_at,strong_auth_method FROM sessions WHERE id=$1", secrets.Hash(session)).Scan(&verified, &method); err != nil || method != "totp" {
		t.Fatal("MFA login did not record verified method and time", err)
	}
	if err := reset(f.session, Reauthentication{}); !errors.Is(err, ErrStepUpRequired) {
		t.Fatal("window crossed into another session", err)
	}
	if err := reset(session, Reauthentication{}); err != nil {
		t.Fatal("recent login was challenged", err)
	}
	if err := reset(session, Reauthentication{OTP: code}); !errors.Is(err, ErrFactor) {
		t.Fatal("an explicitly supplied consumed OTP was accepted", err)
	}
	if _, err := f.svc.ResolveSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	var after time.Time
	if err := f.db.QueryRow("SELECT strong_auth_at FROM sessions WHERE id=$1", secrets.Hash(session)).Scan(&after); err != nil || !after.Equal(verified) {
		t.Fatal("use of the session extended the window", err)
	}
	if err := f.svc.DisableTOTP(ctx, f.user.ID, session, ""); !errors.Is(err, ErrFactor) {
		t.Fatal("window satisfied a personal factor change", err)
	}
	if _, err := f.db.Exec("UPDATE sessions SET strong_auth_at=clock_timestamp()-interval '15 minutes' WHERE id=$1", secrets.Hash(session)); err != nil {
		t.Fatal(err)
	}
	if err := reset(session, Reauthentication{}); !errors.Is(err, ErrStepUpRequired) {
		t.Fatal("expired grant survived", err)
	}
	if err := reset(session, Reauthentication{OTP: otpCode(t, testSecret, time.Now().Add(30*time.Second))}); err != nil {
		t.Fatal("fresh OTP after expiry failed", err)
	}
	if err := reset(session, Reauthentication{}); err != nil {
		t.Fatal("fresh administrative OTP did not reopen the window", err)
	}
	if _, err := f.db.Exec("UPDATE users SET role='user' WHERE id=$1", f.user.ID); err != nil {
		t.Fatal(err)
	}
	if err := reset(session, Reauthentication{}); !errors.Is(err, ErrSecurityDenied) {
		t.Fatal("session grant outlived administrative permission", err)
	}
	if err := f.svc.RevokeSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := reset(session, Reauthentication{}); !errors.Is(err, ErrFactor) {
		t.Fatal("revoked session reused grant", err)
	}
}

func TestSecuritySharedRateLimit(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	other := NewService(f.db, time.Hour, 4, f.svc.ids)
	key := fmt.Sprintf("test:%d", f.user.ID)
	for i := 0; i < 3; i++ {
		if err := f.svc.RateLimit(ctx, key, 3); err != nil {
			t.Fatal(err)
		}
	}
	if err := other.RateLimit(ctx, key, 3); !errors.Is(err, ErrRateLimited) {
		t.Fatal("Panel-local rate limit")
	}
}

func TestSecurityUnknownOutcomeAndExactFailureTarget(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	cause := errors.Join(ErrSecurityUnconfirmed, errors.New("driver-diagnostic-must-not-be-recorded"))
	if err := f.svc.SecurityFailure(ctx, f.user, "auth.totp.enable", cause); !errors.Is(err, ErrSecurityUnconfirmed) {
		t.Fatal("unknown commit signal lost")
	}
	var outcome, details string
	if err := f.db.QueryRow(`SELECT detail->>'outcome',detail::text FROM audit_logs WHERE action='auth.totp.enable.failed'`).Scan(&outcome, &details); err != nil {
		t.Fatal(err)
	}
	if outcome != "unknown" || strings.Contains(details, "driver-diagnostic") {
		t.Fatal("unknown result or diagnostic isolation incorrect")
	}
	target, _, err := f.svc.CreateUser(ctx, "failure-target")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SecurityFailure(ctx, f.user, "user.mfa.reset", ErrSecurityDenied, target.ID); !errors.Is(err, ErrSecurityDenied) {
		t.Fatal(err)
	}
	var targetID, targetName, actorID string
	if err := f.db.QueryRow(`SELECT target,detail->>'resource_name',detail->>'actor_id' FROM audit_logs WHERE action='user.mfa.reset.failed'`).Scan(&targetID, &targetName, &actorID); err != nil {
		t.Fatal(err)
	}
	if targetID != fmt.Sprint(target.ID) || targetName != target.Username || actorID != fmt.Sprint(f.user.ID) {
		t.Fatal("failed reset lost actor or exact target")
	}
}
