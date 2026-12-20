// Package outboundproxy configures the client for one outbound operation.
package outboundproxy

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
)

var (
	ErrInvalid = errors.New("请检查代理类型、主机、端口及认证字段")
	ErrRoute   = errors.New("代理请求失败，请检查代理地址、认证及上游连通性")
)

type View struct {
	Type        string `json:"type"`
	Address     string `json:"address"`
	Username    string `json:"username"`
	HasPassword bool   `json:"has_password"`
}

type Input struct {
	Type     string  `json:"type"`
	Address  string  `json:"address"`
	Username string  `json:"username"`
	Password *string `json:"password,omitempty"`
}

type Config struct {
	view     View
	password string
}

func (c Config) Configured() bool { return c.view.Type != "" }

func (c Config) View() *View {
	if c.view.Type == "" {
		return nil
	}
	v := c.view
	return &v
}

func parse(in Input) (Config, error) {
	cfg := Config{}
	if in.Password != nil {
		cfg.password = *in.Password
	}
	if in.Type == "none" {
		if in.Address != "" || in.Username != "" || cfg.password != "" {
			return Config{}, ErrInvalid
		}
		return cfg, nil
	}
	if in.Type != "http" && in.Type != "socks5" {
		return Config{}, ErrInvalid
	}
	addr := strings.TrimSpace(in.Address)
	if !strings.Contains(addr, "://") {
		addr = in.Type + "://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || len(addr) > 2048 || u.Scheme != in.Type || u.User != nil || u.Hostname() == "" || u.Path != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(addr, "#") {
		return Config{}, ErrInvalid
	}
	host, portText, err := net.SplitHostPort(u.Host)
	port, errPort := strconv.Atoi(portText)
	if err != nil || errPort != nil || port < 1 || port > 65535 || strings.ContainsAny(host, "%\\") ||
		len(in.Username) > 255 || len(cfg.password) > 255 || strings.ContainsAny(in.Username+cfg.password, "\r\n\x00") || (in.Type == "http" && strings.Contains(in.Username, ":")) {
		return Config{}, ErrInvalid
	}
	cfg.view = View{Type: in.Type, Address: net.JoinHostPort(strings.ToLower(host), strconv.Itoa(port)), Username: in.Username, HasPassword: cfg.password != ""}
	return cfg, nil
}

func Open(vault *credential.Vault, binding string, encrypted []byte) (Config, error) {
	if encrypted == nil {
		return Config{}, nil
	}
	if len(encrypted) == 0 {
		return Config{}, ErrInvalid
	}
	if vault == nil {
		return Config{}, credential.ErrUnavailable
	}
	plain, err := vault.Open(binding, encrypted)
	if err != nil {
		return Config{}, err
	}
	defer clear(plain)
	var in Input
	if json.Unmarshal(plain, &in) != nil || in.Type == "" || in.Type == "none" {
		return Config{}, ErrInvalid
	}
	return parse(in)
}

// An omitted update keeps the record. An omitted password is reused only for
// the same endpoint and account; explicit empty clears it.
func Update(vault *credential.Vault, binding string, encrypted []byte, in *Input) ([]byte, error) {
	if in == nil {
		return encrypted, nil
	}
	cfg, err := parse(*in)
	if err != nil || cfg.view.Type == "" {
		return nil, err
	}
	if vault == nil {
		return nil, credential.ErrUnavailable
	}
	if in.Password == nil && len(encrypted) > 0 {
		old, err := Open(vault, binding, encrypted)
		if err != nil {
			return nil, err
		}
		if old.view.Type == cfg.view.Type && old.view.Address == cfg.view.Address && old.view.Username == cfg.view.Username {
			cfg.password = old.password
		}
	}
	plain, err := json.Marshal(Input{Type: cfg.view.Type, Address: cfg.view.Address, Username: cfg.view.Username, Password: &cfg.password})
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	return vault.Seal(binding, plain), nil
}

// Client reuses the existing transport unchanged when no proxy is configured.
// Explicit routing ignores process proxy and NO_PROXY for this client only.
func (c Config) Client(base *http.Client) (*http.Client, func(), error) {
	if c.view.Type == "" {
		return base, func() {}, nil
	}
	rt := base.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	t, ok := rt.(*http.Transport)
	if !ok {
		return nil, nil, ErrRoute
	}
	proxy := &url.URL{Scheme: c.view.Type, Host: c.view.Address}
	if c.view.Username != "" || c.password != "" {
		proxy.User = url.UserPassword(c.view.Username, c.password)
	}
	transport := t.Clone()
	// Clone initializes automatic HTTP/2 on t and copies its TLS config,
	// but not the automatic h2 handler. The copied config would otherwise
	// suppress HTTP/2 setup while still advertising h2 during TLS.
	if transport.Protocols == nil && transport.TLSNextProto == nil && t.TLSNextProto["h2"] != nil {
		transport.ForceAttemptHTTP2 = true
	}
	transport.Proxy = http.ProxyURL(proxy)
	client := *base
	client.Transport = transport
	return &client, transport.CloseIdleConnections, nil
}
