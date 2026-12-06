package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSelfProfileUniquenessAndNickname(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	other, password, err := f.svc.CreateUser(ctx, "occupied-name")
	if err != nil {
		t.Fatal(err)
	}
	_, otherSession, err := f.svc.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	bad := "_invalid"
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Username: &bad}); !errors.Is(err, ErrProfileInvalid) {
		t.Fatal("accepted a username prohibited by account creation", err)
	}
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Username: &other.Username}); !errors.Is(err, ErrStepUpRequired) {
		t.Fatal("username change did not require proof before checking uniqueness", err)
	}
	proof := Reauthentication{Password: f.password}
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Username: &other.Username, Reauthentication: proof}); !errors.Is(err, ErrProfileUsernameUsed) {
		t.Fatal("exact username conflict was not rejected", err)
	}
	caseVariant := "Occupied-Name"
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Username: &caseVariant, Reauthentication: proof}); err != nil {
		t.Fatal("case-distinct names should remain permitted", err)
	}
	if _, _, err := f.svc.Authenticate(ctx, other.Username, f.password); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("login accepted the wrong case", err)
	}
	nickname := "演示昵称"
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, otherSession, ProfileUpdate{Nickname: &nickname}); !errors.Is(err, ErrFactor) {
		t.Fatal("modified a different account with a foreign session", err)
	}
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Nickname: &nickname}); err != nil {
		t.Fatal("non-empty nickname required unnecessary proof", err)
	}
	if _, err := f.svc.UpdateProfile(ctx, other.ID, otherSession, ProfileUpdate{Nickname: &nickname}); err != nil {
		t.Fatal("duplicate nicknames should remain permitted", err)
	}
	invalidLine := "one\ntwo"
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Nickname: &invalidLine}); !errors.Is(err, ErrProfileNickname) {
		t.Fatal("nickname can add a watermark line", err)
	}
	empty := ""
	if u, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Nickname: &empty}); err != nil || u.Nickname != "" {
		t.Fatal("could not clear nickname", err)
	}

	// The unique constraint, rather than a preliminary lookup, arbitrates writes
	// by two sessions attempting to claim the same new name.
	name := "single-winner"
	var start sync.WaitGroup
	start.Add(1)
	results := make(chan error, 2)
	go func() {
		start.Wait()
		_, err := f.svc.UpdateProfile(ctx, f.user.ID, f.session, ProfileUpdate{Username: &name, Reauthentication: proof})
		results <- err
	}()
	go func() {
		start.Wait()
		_, err := f.svc.UpdateProfile(ctx, other.ID, otherSession, ProfileUpdate{Username: &name, Reauthentication: Reauthentication{Password: password}})
		results <- err
	}()
	start.Done()
	first, second := <-results, <-results
	if !(first == nil && errors.Is(second, ErrProfileUsernameUsed) || second == nil && errors.Is(first, ErrProfileUsernameUsed)) {
		t.Fatalf("concurrent identity claims: %v and %v", first, second)
	}
}

func TestRenameUsesTOTPAndPreservesGitHubBinding(t *testing.T) {
	f := newSecurityFixture(t)
	p := installGitHubProvider(t, f)
	ctx := context.Background()
	target, state, err := f.svc.BeginGitHub(ctx, f.user.ID, f.session, Reauthentication{Password: f.password})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.FinishGitHub(ctx, state, f.session, p.authorize(t, target), true); err != nil {
		t.Fatal(err)
	}
	_, session, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	f.seedTOTP(t)
	_, oldPending, err := f.svc.Authenticate(ctx, f.user.Username, f.password)
	if !errors.Is(err, ErrSecondFactor) {
		t.Fatal("the old login did not reach second factor", err)
	}
	var originalHandle string
	if err := f.db.QueryRow(`SELECT encode(webauthn_handle,'hex') FROM users WHERE id=$1`, f.user.ID).Scan(&originalHandle); err != nil {
		t.Fatal(err)
	}
	name := "renamed-oauth-user"
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, session, ProfileUpdate{
		Username: &name, Reauthentication: Reauthentication{Password: f.password},
	}); !errors.Is(err, ErrFactor) {
		t.Fatal("password bypassed enrolled TOTP", err)
	}
	code := otpCode(t, testSecret, time.Now())
	if _, err := f.svc.UpdateProfile(ctx, f.user.ID, session, ProfileUpdate{Username: &name, Reauthentication: Reauthentication{OTP: code}}); err != nil {
		t.Fatal("rename with valid TOTP failed", err)
	}
	if pending, _ := f.svc.PendingStatus(ctx, oldPending); pending {
		t.Fatal("old password login still has a usable second factor after rename")
	}
	var handle string
	if err := f.db.QueryRow(`SELECT encode(webauthn_handle,'hex') FROM users WHERE id=$1`, f.user.ID).Scan(&handle); err != nil || handle != originalHandle {
		t.Fatal("WebAuthn user handle changed", err)
	}
	if u, err := f.svc.ResolveSession(ctx, session); err != nil || u.Username != name {
		t.Fatal("existing authenticated session was revoked", err)
	}
	target, state, err = f.svc.BeginGitHub(ctx, 0, "", Reauthentication{})
	if err != nil {
		t.Fatal(err)
	}
	u, pending, err := f.svc.FinishGitHub(ctx, state, "", p.authorize(t, target), false)
	if !errors.Is(err, ErrSecondFactor) || u.ID != f.user.ID || u.Username != name {
		t.Fatal("bound GitHub ID could not start login to the renamed account", err)
	}
	if valid, _ := f.svc.PendingStatus(ctx, pending); !valid {
		t.Fatal("GitHub second-factor state was not issued for the renamed account")
	}
}
