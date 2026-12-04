package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"golang.org/x/net/publicsuffix"
	"gopkg.in/yaml.v3"
)

// Passkey identifies the relying party explicitly; request and proxy headers
// must never decide which RP ID or origins the verifier accepts.
type Passkey struct {
	Enabled bool     `yaml:"enabled" json:"enabled"`
	RPID    string   `yaml:"rp_id" json:"rp_id"`
	Origins []string `yaml:"origins" json:"origins"`
}

// GitHub keeps application secrets out of YAML, like the credential master key.
// Provider endpoints are fixed by the implementation, not deployment settings.
type GitHub struct {
	Enabled      bool   `yaml:"enabled" json:"enabled"`
	ClientID     string `yaml:"client_id" json:"client_id"`
	ClientSecret string `yaml:"-" json:"-"`
	CallbackURL  string `yaml:"callback_url" json:"callback_url"`
}

// UnmarshalYAML retains the legacy provider blocks without interpreting them
// during startup parsing. Obsolete provider values cannot stop an upgraded Panel.
func (a *Auth) UnmarshalYAML(node *yaml.Node) error {
	fields := struct {
		SessionTTLHours int       `yaml:"session_ttl_hours"`
		BcryptCost      int       `yaml:"bcrypt_cost"`
		CookieSecure    bool      `yaml:"cookie_secure"`
		Disabled        bool      `yaml:"disabled"`
		Passkey         yaml.Node `yaml:"passkey"`
		GitHub          yaml.Node `yaml:"github"`
	}{SessionTTLHours: a.SessionTTLHours, BcryptCost: a.BcryptCost, CookieSecure: a.CookieSecure, Disabled: a.Disabled}
	if err := node.Decode(&fields); err != nil {
		return fmt.Errorf("invalid field type in auth startup configuration")
	}
	a.SessionTTLHours, a.BcryptCost, a.CookieSecure, a.Disabled = fields.SessionTTLHours, fields.BcryptCost, fields.CookieSecure, fields.Disabled
	a.passkeyYAML, a.githubYAML = fields.Passkey, fields.GitHub
	return nil
}

func (a Auth) legacyExternalLogin(dotEnv map[string]string) (Auth, error) {
	if a.passkeyYAML.Kind != 0 && a.passkeyYAML.Decode(&a.Passkey) != nil {
		return Auth{}, fmt.Errorf("invalid field type in legacy auth.passkey configuration")
	}
	if a.githubYAML.Kind != 0 && a.githubYAML.Decode(&a.GitHub) != nil {
		return Auth{}, fmt.Errorf("invalid field type in legacy auth.github configuration")
	}
	a.passkeyYAML, a.githubYAML = yaml.Node{}, yaml.Node{}
	resolve := func(key string) (string, bool) {
		if value, ok := os.LookupEnv(key); ok {
			return value, true
		}
		value, ok := dotEnv[key]
		return value, ok
	}
	for key, field := range map[string]*string{
		"AUTH_PASSKEY_RP_ID": &a.Passkey.RPID, "AUTH_GITHUB_CLIENT_ID": &a.GitHub.ClientID,
		"AUTH_GITHUB_CLIENT_SECRET": &a.GitHub.ClientSecret, "AUTH_GITHUB_CALLBACK_URL": &a.GitHub.CallbackURL,
	} {
		if value, ok := resolve(key); ok {
			*field = value
		}
	}
	if value, ok := resolve("AUTH_PASSKEY_ORIGINS"); ok {
		a.Passkey.Origins = strings.Split(value, ",")
	}
	for _, feature := range []struct {
		key     string
		enabled *bool
	}{
		{"AUTH_PASSKEY_ENABLED", &a.Passkey.Enabled}, {"AUTH_GITHUB_ENABLED", &a.GitHub.Enabled},
	} {
		if value, ok := resolve(feature.key); ok {
			enabled, err := strconv.ParseBool(value)
			if err != nil {
				return Auth{}, fmt.Errorf("%s must be a boolean", feature.key)
			}
			*feature.enabled = enabled
		}
	}
	return a, nil
}

func (a Auth) ValidateExternalLogin() error {
	if a.Passkey.Enabled || a.GitHub.Enabled {
		if a.Disabled || !a.CookieSecure {
			return fmt.Errorf("Passkey 和 GitHub 登录需要真实认证及 auth.cookie_secure=true")
		}
	}
	if a.Passkey.Enabled {
		rp := a.Passkey.RPID
		if !authenticationHostname(rp) || net.ParseIP(rp) != nil {
			return fmt.Errorf("auth.passkey.rp_id 必须是小写域名，不含协议、端口或路径")
		}
		if suffix, _ := publicsuffix.PublicSuffix(rp); suffix == rp && rp != "localhost" {
			return fmt.Errorf("auth.passkey.rp_id 不能是公共后缀")
		}
		if len(a.Passkey.Origins) == 0 {
			return fmt.Errorf("auth.passkey.origins 至少需要一个明确的 HTTPS Origin")
		}
		seen := make(map[string]bool)
		for _, origin := range a.Passkey.Origins {
			u, err := authenticationURL(origin)
			if err != nil || u.Path != "" || seen[origin] {
				return fmt.Errorf("auth.passkey.origins 必须是无路径、不重复的 HTTPS Origin")
			}
			if u.Hostname() != rp && !strings.HasSuffix(u.Hostname(), "."+rp) {
				return fmt.Errorf("auth.passkey.origins 必须属于配置的 RP ID")
			}
			seen[origin] = true
		}
	}
	if a.GitHub.Enabled {
		if a.GitHub.ClientID == "" || len(a.GitHub.ClientID) > 256 || strings.TrimSpace(a.GitHub.ClientID) != a.GitHub.ClientID || a.GitHub.ClientSecret == "" {
			return fmt.Errorf("GitHub 登录需要有效的 Client ID 和 Client Secret")
		}
		u, err := authenticationURL(a.GitHub.CallbackURL)
		if err != nil || u.Path != "/api/auth/github/callback" || u.RawPath != "" {
			return fmt.Errorf("auth.github.callback_url 必须是明确的 HTTPS /api/auth/github/callback 地址")
		}
	}
	return nil
}

func authenticationURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || strings.ContainsAny(raw, "\\#") {
		return nil, fmt.Errorf("认证地址无效")
	}
	if u.Scheme != "https" || u.User != nil || u.Opaque != "" || !authenticationHostname(u.Hostname()) || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("认证地址必须是无凭据、查询和片段的 HTTPS 地址")
	}
	if u.Host != u.Hostname() {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 || u.Host != u.Hostname()+":"+strconv.Itoa(port) {
			return nil, fmt.Errorf("认证地址端口无效")
		}
	}
	return u, nil
}

func authenticationHostname(host string) bool {
	if host == "" || len(host) > 253 || strings.ToLower(host) != host {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}
