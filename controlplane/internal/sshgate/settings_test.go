package sshgate

import (
	"strings"
	"testing"
)

func TestGatewayConfig(t *testing.T) {
	cfg := Config{Enabled: true, ListenIP: "::", ListenPort: 2222, PublicHost: "ops.example.com", PublicPort: 22, PublicKeyAuth: true, IdleMinutes: 30, MaxConnectionsPerUser: 20}
	if !cfg.valid() {
		t.Fatal("valid listener rejected")
	}
	for _, name := range []string{"ops.example.com.", "localhost", "127.0.0.1", "::1", "2001:db8::1"} {
		if !validHost(name) {
			t.Errorf("valid host %q", name)
		}
	}
	for _, name := range []string{"", "-F", "foo..example", "example-", "foo\nProxyCommand x", "%h", "a;id", "0.0.0.0", "::", "::ffff:127.0.0.1", "224.0.0.1", "1000.0.0.0", "[::1]", "fe80::1%zone", strings.Repeat("a", 64) + ".test"} {
		if validHost(name) {
			t.Errorf("accepted %q", name)
		}
	}
	cfg.PublicKeyAuth = false
	if cfg.valid() {
		t.Fatal("no authentication configured")
	}
	cfg.KeyboardInteractive = true
	if !cfg.valid() {
		t.Fatal("keyboard-interactive only")
	}
	cfg.RequireKeyTOTP = true
	if cfg.valid() {
		t.Fatal("key TOTP enabled without key auth")
	}
	cfg.PublicKeyAuth = true
	cfg.ListenIP = "0.0.0.0"
	cfg.PublicHost = ""
	if cfg.valid() {
		t.Fatal("missing public host")
	}
	cfg.Enabled = false
	if !cfg.valid() {
		t.Fatal("disabled setting must allow empty host")
	}
}

func TestGatewayMenuLabel(t *testing.T) {
	if got := label("db\x1b[31m\n\u202e01"); got != "db [31m  01" {
		t.Fatalf("terminal controls leaked into %q", got)
	}
}
