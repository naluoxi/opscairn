package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestPasskeyConfigurationBoundaries(t *testing.T) {
	for _, test := range []struct {
		rp, origin string
		valid      bool
	}{
		{"example.com", "https://panel.example.com", true},
		{"panel.example.com", "https://panel.example.com:8443", true},
		{"localhost", "https://localhost:5173", true},
		{"example.com", "http://panel.example.com", false},
		{"example.com", "https://panel.example.com/", false},
		{"example.com", "https://panel.example.com/path", false},
		{"example.com", "https://panel.example.com?", false},
		{"example.com", "https://panel.example.com#", false},
		{"example.com", "https://panel.example.com?token=secret", false},
		{"example.com", "https://user:secret@panel.example.com", false},
		{"example.com", "https://panel.example.com:", false},
		{"example.com", "https://panel.example.com:0", false},
		{"example.com", "https://panel.example.com:65536", false},
		{"example.com", "https://panel.example.com:0443", false},
		{"example.com", "https://panel.example.com.evil.test", false},
		{"example.com", "https://evilexample.com", false},
		{"example.com", "https://*.example.com", false},
		{"example.com", "https://PANEL.example.com", false},
		{"example.com", "https://panel.example.com.", false},
		{"com", "https://example.com", false},
		{"co.uk", "https://example.co.uk", false},
		{"github.io", "https://project.github.io", false},
		{"https://example.com", "https://example.com", false},
		{"example.com:443", "https://example.com", false},
		{"EXAMPLE.com", "https://example.com", false},
		{"127.0.0.1", "https://127.0.0.1", false},
		{"", "https://panel.example.com", false},
		{"example.com", "", false},
	} {
		t.Run(test.rp+"/"+test.origin, func(t *testing.T) {
			a := Auth{CookieSecure: true, Passkey: Passkey{Enabled: true, RPID: test.rp, Origins: []string{test.origin}}}
			if err := a.ValidateExternalLogin(); (err == nil) != test.valid {
				t.Fatalf("valid=%v, error=%v", test.valid, err)
			}
		})
	}
	a := Auth{CookieSecure: true, Passkey: Passkey{Enabled: true, RPID: "example.com"}}
	if err := a.ValidateExternalLogin(); err == nil {
		t.Fatal("missing origins accepted")
	}
	a.Passkey.Origins = []string{"https://example.com", "https://example.com"}
	if err := a.ValidateExternalLogin(); err == nil {
		t.Fatal("duplicate origins accepted")
	}
}

func TestExternalLoginRequiresSecureAuthenticatedCookies(t *testing.T) {
	const want = "Passkey 和 GitHub 登录需要真实认证及 auth.cookie_secure=true"
	for name, valid := range map[string]Auth{
		"Passkey": {
			CookieSecure: true,
			Passkey:      Passkey{Enabled: true, RPID: "example.com", Origins: []string{"https://panel.example.com"}},
		},
		"GitHub": {
			CookieSecure: true,
			GitHub: GitHub{
				Enabled: true, ClientID: "test-client", ClientSecret: "test-secret",
				CallbackURL: "https://panel.example.com/api/auth/github/callback",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := valid.ValidateExternalLogin(); err != nil {
				t.Fatalf("valid configuration rejected: %v", err)
			}
			t.Run("cookie_secure=false", func(t *testing.T) {
				a := valid
				a.CookieSecure = false
				if err := a.ValidateExternalLogin(); err == nil || err.Error() != want {
					t.Fatalf("got %v, want %q", err, want)
				}
			})
			t.Run("disabled=true", func(t *testing.T) {
				a := valid
				a.Disabled = true
				if err := a.ValidateExternalLogin(); err == nil || err.Error() != want {
					t.Fatalf("got %v, want %q", err, want)
				}
			})
		})
	}
	if err := (Auth{}).ValidateExternalLogin(); err != nil {
		t.Fatalf("existing password-only configuration rejected: %v", err)
	}
}

func TestGitHubCallbackConfiguration(t *testing.T) {
	for _, callback := range []string{
		"https://panel.example.com/api/auth/github/callback",
		"https://localhost:5173/api/auth/github/callback",
	} {
		a := Auth{CookieSecure: true, GitHub: GitHub{Enabled: true, ClientID: "test-client", ClientSecret: "test-secret", CallbackURL: callback}}
		if err := a.ValidateExternalLogin(); err != nil {
			t.Fatal(err)
		}
	}
	for _, callback := range []string{
		"", "http://panel.example.com/api/auth/github/callback",
		"https://panel.example.com/api/auth/github/callback?",
		"https://panel.example.com/api/auth/github/callback#",
		"https://user:secret@panel.example.com/api/auth/github/callback",
		"https://panel.example.com/api/auth/github/%63allback",
		"https://panel.example.com/login",
	} {
		a := Auth{CookieSecure: true, GitHub: GitHub{Enabled: true, ClientID: "test-client", ClientSecret: "test-secret", CallbackURL: callback}}
		if err := a.ValidateExternalLogin(); err == nil {
			t.Fatalf("unsafe callback accepted: %s", callback)
		}
	}
	for _, field := range []string{"client_id", "client_secret"} {
		a := Auth{CookieSecure: true, GitHub: GitHub{Enabled: true, ClientID: "test-client", ClientSecret: "test-secret", CallbackURL: "https://panel.example.com/api/auth/github/callback"}}
		if field == "client_id" {
			a.GitHub.ClientID = ""
		} else {
			a.GitHub.ClientSecret = ""
		}
		if err := a.ValidateExternalLogin(); err == nil || strings.Contains(err.Error(), "test-secret") {
			t.Fatalf("missing %s was accepted or secret leaked", field)
		}
	}
}

func TestExternalLoginEnvironmentAndSecretIsolation(t *testing.T) {
	path := writeConfig(t, `database:
  name: opscairn
  user: opscairn
auth:
  cookie_secure: true
  github:
    client_secret: yaml-must-not-be-used
`)
	t.Setenv("AUTH_GITHUB_ENABLED", "true")
	t.Setenv("AUTH_GITHUB_CLIENT_ID", "process-client")
	t.Setenv("AUTH_GITHUB_CLIENT_SECRET", "process-secret")
	t.Setenv("AUTH_GITHUB_CALLBACK_URL", "https://panel.example.com/api/auth/github/callback")
	t.Setenv("AUTH_PASSKEY_ENABLED", "true")
	t.Setenv("AUTH_PASSKEY_RP_ID", "example.com")
	t.Setenv("AUTH_PASSKEY_ORIGINS", "https://panel.example.com,https://second.example.com:8443")
	cfg, err := Load(path, writeDotEnv(t, "AUTH_GITHUB_CLIENT_ID=dotenv-client\nAUTH_GITHUB_CLIENT_SECRET=dotenv-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.GitHub.ClientID != "process-client" || cfg.Auth.GitHub.ClientSecret != "process-secret" || len(cfg.Auth.Passkey.Origins) != 2 {
		t.Fatal("external login environment precedence failed")
	}
	t.Setenv("AUTH_GITHUB_CLIENT_SECRET", "")
	if _, err := Load(path, ""); err == nil {
		t.Fatal("YAML secret used instead of required environment secret")
	}
	for _, key := range []string{"AUTH_GITHUB_ENABLED", "AUTH_PASSKEY_ENABLED"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "invalid-secret-value")
			_, err := Load(path, "")
			if err == nil || strings.Contains(fmt.Sprint(err), "invalid-secret-value") {
				t.Fatal("invalid boolean accepted or value leaked")
			}
		})
	}
}
