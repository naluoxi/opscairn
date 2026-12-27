package auth

import (
	"errors"
	"testing"
	"time"
)

func TestSSHCredentialFailureClassification(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	f.execOne(t, "UPDATE users SET ssh_access_enabled=true WHERE id=$1", f.user.ID)
	f.seedTOTP(t)
	if _, err := f.svc.SSHPassword(ctx, "unknown-user", f.password); !errors.Is(err, ErrSSHUnknownUser) {
		t.Fatalf("unexpected unknown-user result: %v", err)
	}
	if _, err := f.svc.SSHPassword(ctx, f.user.Username, f.password+"!"); err != ErrInvalidCredentials {
		t.Fatalf("unexpected bad-password result: %v", err)
	}
	a, err := f.svc.SSHPassword(ctx, f.user.Username, f.password)
	if err != nil || !a.HasTOTP {
		t.Fatal("missing OTP challenge", err)
	}
	if err = f.svc.SSHVerifyOTP(ctx, a, "xxxxxx"); !errors.Is(err, ErrSSHInvalidOTP) {
		t.Fatalf("unexpected bad-OTP result: %v", err)
	}
	code := otpCode(t, testSecret, time.Now())
	if err = f.svc.SSHVerifyOTP(ctx, a, code); err != nil {
		t.Fatal(err)
	}
	if err = f.svc.SSHVerifyOTP(ctx, a, code); !errors.Is(err, ErrSSHInvalidOTP) {
		t.Fatalf("unexpected replay result: %v", err)
	}
	f.execOne(t, "UPDATE users SET security_version=security_version+1 WHERE id=$1", a.ID)
	if err = f.svc.SSHVerifyOTP(ctx, a, code); !errors.Is(err, ErrFactor) || errors.Is(err, ErrSSHInvalidOTP) {
		t.Fatal("account change must not count as an incorrect code", err)
	}
}
