package auth

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func requireStepUp(t *testing.T, err error, operation string) StepUpScope {
	t.Helper()
	var scope StepUpScope
	if !errors.As(err, &scope) || scope.Operation != operation || !scope.valid() {
		t.Fatalf("expected a scoped %s challenge, got %v", operation, err)
	}
	return scope
}

func TestStepUpReceiptBindingExpiryAndRevocation(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	installGitHubProvider(t, f)
	name := "new-sign-in-name"
	rename := func(session string, name string, proof Reauthentication) error {
		_, err := f.svc.UpdateProfile(ctx, f.user.ID, session, ProfileUpdate{Username: &name, Reauthentication: proof})
		return err
	}
	scope := requireStepUp(t, rename(f.session, name, Reauthentication{}), changeUsername)
	issue := func() Reauthentication {
		t.Helper()
		ticket, err := f.svc.VerifyStepUp(ctx, f.user.ID, f.session, scope, Reauthentication{Password: f.password})
		if err != nil || len(ticket) != 64 {
			t.Fatal("password receipt was not issued", err)
		}
		return Reauthentication{Ticket: ticket}
	}
	proof := issue()
	other, password, err := f.svc.CreateUser(ctx, "other-member")
	if err != nil {
		t.Fatal(err)
	}
	_, otherSession, err := f.svc.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateProfile(ctx, other.ID, otherSession, ProfileUpdate{Username: &name, Reauthentication: proof}); !errors.Is(err, ErrFactor) {
		t.Fatal("receipt crossed accounts", err)
	}
	_, separate, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	if err := rename(separate, name, proof); !errors.Is(err, ErrFactor) {
		t.Fatal("receipt crossed sessions", err)
	}
	if err := rename(f.session, "different-target", proof); !errors.Is(err, ErrFactor) {
		t.Fatal("receipt changed target", err)
	}
	if _, _, err := f.svc.BeginGitHub(ctx, f.user.ID, f.session, proof); !errors.Is(err, ErrFactor) {
		t.Fatal("receipt changed operation", err)
	}
	var strong bool
	if err := f.db.QueryRow("SELECT strong_auth_at IS NOT NULL FROM sessions WHERE id=$1", secrets.Hash(f.session)).Scan(&strong); err != nil || strong {
		t.Fatal("password verification opened the MFA window", err)
	}
	expired := issue()
	if _, err := f.db.Exec("UPDATE auth_flows SET expires_at=clock_timestamp() WHERE id=$1", secrets.Hash(expired.Ticket)); err != nil {
		t.Fatal(err)
	}
	if err := rename(f.session, name, expired); !errors.Is(err, ErrFactor) {
		t.Fatal("expired receipt accepted", err)
	}
	versionBound := issue()
	if err := rename(f.session, name, proof); err != nil {
		t.Fatal(err)
	}
	// Renaming preserves the login session but advances its account security version.
	if _, err := f.svc.ResolveSession(ctx, f.session); err != nil {
		t.Fatal(err)
	}
	if err := rename(f.session, "newer-name", Reauthentication{Password: f.password}); err != nil {
		t.Fatal(err)
	}
	if err := rename(f.session, name, versionBound); !errors.Is(err, ErrFactor) {
		t.Fatal("stale account version accepted", err)
	}
	revoked := issue()
	if err := f.svc.RevokeSession(ctx, f.session); err != nil {
		t.Fatal(err)
	}
	if err := rename(f.session, name, revoked); !errors.Is(err, ErrFactor) {
		t.Fatal("revoked session retained its ticket", err)
	}
}

func TestStepUpReceiptConcurrentConsumption(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	installGitHubProvider(t, f)
	_, _, err := f.svc.BeginGitHub(ctx, f.user.ID, f.session, Reauthentication{})
	scope := requireStepUp(t, err, bindGitHub)
	ticket, err := f.svc.VerifyStepUp(ctx, f.user.ID, f.session, scope, Reauthentication{Password: f.password})
	if err != nil {
		t.Fatal(err)
	}
	const clients = 6
	start := make(chan struct{})
	results := make(chan error, clients)
	var wg sync.WaitGroup
	for range clients {
		wg.Go(func() {
			<-start
			_, _, err := f.svc.BeginGitHub(ctx, f.user.ID, f.session, Reauthentication{Ticket: ticket})
			results <- err
		})
	}
	close(start)
	wg.Wait()
	close(results)
	var accepted int
	for err := range results {
		if err == nil {
			accepted++
		} else if !errors.Is(err, ErrFactor) {
			t.Fatal(err)
		}
	}
	var states int
	if err := f.db.QueryRow("SELECT count(*) FROM auth_flows WHERE purpose='github_bind'").Scan(&states); err != nil || accepted != 1 || states != 1 {
		t.Fatalf("expected one receipt consumption and one OAuth state, got %d and %d (%v)", accepted, states, err)
	}
}

func TestPersonalStepUpPolicyAndKeyOwnership(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	installGitHubProvider(t, f)
	f.seedTOTP(t)
	_, pending, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
	if !errors.Is(err, ErrSecondFactor) {
		t.Fatal(err)
	}
	_, session, err := f.svc.FinishOTPLogin(ctx, pending, otpCode(t, testSecret, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := f.svc.CreateUser(ctx, "other-owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO account_passkeys(id,user_id,name,rp_id,credential) VALUES
('own',$1,'first','localhost','{}'),('foreign',$2,'second','localhost','{}')`, f.user.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	var before, after time.Time
	stamp := "SELECT strong_auth_at FROM sessions WHERE id=$1"
	if err := f.db.QueryRow(stamp, secrets.Hash(session)).Scan(&before); err != nil {
		t.Fatal(err)
	}
	empty := Reauthentication{}
	if err := f.svc.RenamePasskey(ctx, f.user.ID, session, "own", "new label", empty); err != nil {
		t.Fatal("MFA login did not cover key label", err)
	}
	if err := f.svc.RenamePasskey(ctx, f.user.ID, session, "foreign", "new label", empty); !errors.Is(err, ErrFactor) {
		t.Fatal("key ownership not enforced", err)
	}
	if err := f.db.QueryRow(stamp, secrets.Hash(session)).Scan(&after); err != nil || !after.Equal(before) {
		t.Fatal("renaming extended the window", err)
	}
	requireStepUp(t, f.svc.RenamePasskey(ctx, f.user.ID, f.session, "own", "new label", empty), renamePasskey)
	// Keep the account older than both test timestamps so only the fixed
	// window, independently of a factor change, determines these decisions.
	if _, err := f.db.Exec("UPDATE users SET security_changed_at=clock_timestamp()-interval '1 hour' WHERE id=$1", f.user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE sessions SET strong_auth_at=clock_timestamp()-interval '14 minutes 50 seconds' WHERE id=$1", secrets.Hash(session)); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RenamePasskey(ctx, f.user.ID, session, "own", "inside window", empty); err != nil {
		t.Fatal("recent MFA ended before fifteen minutes", err)
	}
	if _, err := f.db.Exec("UPDATE sessions SET strong_auth_at=clock_timestamp()-interval '15 minutes' WHERE id=$1", secrets.Hash(session)); err != nil {
		t.Fatal(err)
	}
	requireStepUp(t, f.svc.RenamePasskey(ctx, f.user.ID, session, "own", "at expiry", empty), renamePasskey)
	if _, err := f.db.Exec("UPDATE sessions SET strong_auth_at=$2 WHERE id=$1", secrets.Hash(session), before); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.svc.BeginGitHub(ctx, f.user.ID, session, empty)
	requireStepUp(t, err, bindGitHub)
	requireStepUp(t, f.svc.UnbindGitHub(ctx, f.user.ID, session, empty), unbindGitHub)
	name := "new-name"
	_, err = f.svc.UpdateProfile(ctx, f.user.ID, session, ProfileUpdate{Username: &name})
	requireStepUp(t, err, changeUsername)
	_, _, err = f.svc.BeginPasskeyRegistration(ctx, f.user.ID, session, "additional", empty)
	requireStepUp(t, err, addPasskey)
	scope := requireStepUp(t, f.svc.DeletePasskey(ctx, f.user.ID, session, "own", empty), revokePasskey)
	if _, err := f.svc.VerifyStepUp(ctx, f.user.ID, session, scope, Reauthentication{Password: f.password}); !errors.Is(err, ErrFactor) {
		t.Fatal("MFA degraded to password", err)
	}
	next := otpCode(t, testSecret, time.Now().Add(30*time.Second))
	ticket, err := f.svc.VerifyStepUp(ctx, f.user.ID, session, scope, Reauthentication{OTP: next})
	if err != nil {
		t.Fatal(err)
	}
	proof := Reauthentication{Ticket: ticket}
	if err := f.svc.DeletePasskey(ctx, f.user.ID, session, "foreign", proof); !errors.Is(err, ErrFactor) {
		t.Fatal("substituted credential accepted", err)
	}
	if err := f.svc.ResetOtherMFA(ctx, f.user.ID, session, other.ID, proof); !errors.Is(err, ErrSecurityDenied) {
		t.Fatal("member gained admin permission", err)
	}
	if err := f.svc.DeletePasskey(ctx, f.user.ID, session, "own", proof); err != nil {
		t.Fatal("lost key could not be revoked with TOTP", err)
	}
	if _, err := f.svc.ResolveSession(ctx, session); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("key revocation kept session alive", err)
	}
}
