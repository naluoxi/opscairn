package auth

import (
	"errors"
	"testing"
	"time"
)

func TestBrowserLocaleInitializesOnlyMissingPreferences(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	u, err := f.svc.ResolveSession(ctx, f.session)
	if err != nil || !u.LocaleUnset || u.Locale != DefaultLocale {
		t.Fatalf("expected an existing session without a saved preference: %+v, %v", u, err)
	}
	initialize := func(locale, want string) {
		t.Helper()
		got, err := f.svc.SetLocale(ctx, f.user, f.session, f.user.ID, locale, true)
		if err != nil || got != want {
			t.Fatalf("initialize %s: got %q, %v; want %q", locale, got, err, want)
		}
	}
	initialize("en-US", "en-US")
	initialize("fr-FR", "en-US")
	if err := f.svc.PutLocale(ctx, f.user, f.session, f.user.ID, DefaultLocale); err != nil {
		t.Fatal(err)
	}
	initialize("en-US", DefaultLocale)
	u, _, err = f.svc.Authenticate(ctx, f.user.Username, f.password)
	if err != nil || u.LocaleUnset || u.Locale != DefaultLocale {
		t.Fatalf("explicitly saved default was lost: %+v, %v", u, err)
	}
}

func TestAccountLocaleUsesOnlyVerifiedSession(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	chosen := WithLoginLocale(ctx, "en-US")
	assertLocale := func(expected string) {
		t.Helper()
		u, err := f.svc.ResolveSession(ctx, f.session)
		if err != nil || u.Locale != expected {
			t.Fatalf("existing session locale: got %+v, %v; want %s", u, err, expected)
		}
	}
	assertLocale(DefaultLocale)
	if _, _, err := f.svc.Authenticate(chosen, f.user.Username, "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("bad password: %v", err)
	}
	assertLocale(DefaultLocale)
	u, _, err := f.svc.Authenticate(chosen, f.user.Username, f.password)
	if err != nil || u.Locale != "en-US" {
		t.Fatalf("verified login didn't return its choice: %+v %v", u, err)
	}
	assertLocale("en-US")
	if u, _, err := f.svc.Authenticate(ctx, f.user.Username, f.password); err != nil || u.Locale != "en-US" {
		t.Fatalf("absent choice overwrote preference: %+v %v", u, err)
	}
	other, otherPassword, err := f.svc.CreateUser(ctx, "locale-other")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := f.svc.Authenticate(ctx, other.Username, otherPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.PutLocale(ctx, other, otherToken, f.user.ID, DefaultLocale); !errors.Is(err, ErrPreferencesDenied) {
		t.Fatalf("stale tab identity was accepted: %v", err)
	}
	if err := f.svc.PutLocale(ctx, f.user, otherToken, f.user.ID, DefaultLocale); !errors.Is(err, ErrPreferencesDenied) {
		t.Fatalf("wrong account's cookie was accepted: %v", err)
	}
	assertLocale("en-US")
	for _, locale := range []string{"zh-TW", "ja-JP", "ko-KR", "es-ES", "pt-BR", "fr-FR", "de-DE"} {
		if err := f.svc.PutLocale(ctx, f.user, f.session, f.user.ID, locale); err != nil {
			t.Fatalf("save %s: %v", locale, err)
		}
		assertLocale(locale)
	}
	if err := f.svc.PutLocale(ctx, f.user, f.session, f.user.ID, "fr-CA"); !errors.Is(err, ErrPreferencesInvalid) {
		t.Fatalf("unsupported locale was accepted: %v", err)
	}
	assertLocale("de-DE")
	if err := f.svc.PutLocale(ctx, f.user, f.session, f.user.ID, DefaultLocale); err != nil {
		t.Fatal(err)
	}
	assertLocale(DefaultLocale)

	f.seedTOTP(t)
	chosen = WithLoginLocale(ctx, "ja-JP")
	_, state, err := f.svc.Authenticate(chosen, f.user.Username, f.password)
	if !errors.Is(err, ErrSecondFactor) || state == "" {
		t.Fatalf("password did not require MFA: %v", err)
	}
	readLocale := func(expected string) {
		t.Helper()
		var locale string
		if err := f.db.QueryRow("SELECT locale FROM user_locale_preferences WHERE user_id=$1", f.user.ID).Scan(&locale); err != nil || locale != expected {
			t.Fatalf("stored locale = %q, %v, want %q", locale, err, expected)
		}
	}
	readLocale(DefaultLocale)
	if _, _, err := f.svc.FinishOTPLogin(ctx, state, "not-an-otp"); !errors.Is(err, ErrFactor) {
		t.Fatalf("bad second factor: %v", err)
	}
	readLocale(DefaultLocale)
	_, state, err = f.svc.Authenticate(chosen, f.user.Username, f.password)
	if !errors.Is(err, ErrSecondFactor) {
		t.Fatal(err)
	}
	if u, _, err := f.svc.FinishOTPLogin(ctx, state, otpCode(t, testSecret, time.Now())); err != nil || u.Locale != "ja-JP" {
		t.Fatalf("verified factor lost pending choice: %+v %v", u, err)
	}
	readLocale("ja-JP")
	if u, err := f.svc.ResolveSession(ctx, otherToken); err != nil || u.Locale != DefaultLocale {
		t.Fatalf("isolated account modified: %+v %v", u, err)
	}
}
