package main

import (
	"bytes"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"strings"
	"testing"
)

func TestMFAResetRequiresExactInteractiveConfirmation(t *testing.T) {
	user := &auth.User{ID: 123, Username: "recovery-admin", Role: "admin"}
	for _, input := range []string{"", "other\n", "recovery-admin", "recovery-admin \n"} {
		called := false
		var output bytes.Buffer
		err := confirmMFAReset(strings.NewReader(input), &output, user, func() error { called = true; return nil })
		if err == nil || called {
			t.Fatal("unconfirmed reset executed")
		}
		if !strings.Contains(output.String(), "123") || !strings.Contains(output.String(), "管理员: true") {
			t.Fatal("exact target not displayed")
		}
	}
	called := false
	var output bytes.Buffer
	if err := confirmMFAReset(strings.NewReader("recovery-admin\n"), &output, user, func() error { called = true; return nil }); err != nil || !called {
		t.Fatal("confirmed exact administrator reset failed")
	}
}
