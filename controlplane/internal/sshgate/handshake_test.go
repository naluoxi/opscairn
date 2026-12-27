package sshgate

import (
	"context"
	"crypto/rsa"
	"errors"
	"io"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

func TestHandshakeDenial(t *testing.T) {
	for _, tc := range []struct {
		input       error
		want, audit string
	}{
		{auth.ErrSSHUnknownUser, "invalid_user", "authentication_failed"},
		{auth.ErrInvalidCredentials, "password", "authentication_failed"},
		{auth.ErrSSHInvalidOTP, "otp", "authentication_failed"},
		{auth.ErrFactor, "", "authentication_failed"},
		{auth.ErrRateLimited, "", "rate_limited"},
		{auth.ErrSecurityUnavailable, "", "storage_error"},
		{errLogin, "", "authentication_failed"},
	} {
		var a authentication
		if _, err := a.refuse(tc.input); err != errLogin {
			t.Fatal("different refusal sent to SSH client")
		}
		if got, code := a.denial(io.EOF); got != tc.want || code != tc.audit {
			t.Errorf("%v classified as %q %q", tc.input, got, code)
		}
		a.ID = 1
		if got, _ := a.denial(io.EOF); got != "" {
			t.Error("post-authentication disconnect counted")
		}
	}
	a := authentication{candidate: "publickey"}
	for _, err := range []error{io.EOF, context.DeadlineExceeded, errors.New("ssh: signature did not verify"), errProxyHeader} {
		if reason, _ := a.denial(err); reason != "" {
			t.Errorf("ambiguous failure %v counted", err)
		}
	}
	if got, _ := a.denial(rsa.ErrVerification); got != "publickey" {
		t.Fatal("missing signature failure")
	}
}
