package oauth

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/publicnet"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/net/publicsuffix"
)

// MCP clients are public clients. Redirects are registered, never supplied
// just by an authorization request. Display names are not a trust signal.
type Client struct {
	ID            string   `json:"client_id"`
	Name          string   `json:"client_name"`
	RedirectURIs  []string `json:"redirect_uris"`
	GrantTypes    []string `json:"grant_types"`
	ResponseTypes []string `json:"response_types"`
	AuthMethod    string   `json:"token_endpoint_auth_method"`
}

func registration(id string) string {
	if strings.HasPrefix(id, "https://") {
		return "cimd"
	}
	return "dcr"
}

func (c *Client) validate() error {
	if c.AuthMethod != "" && c.AuthMethod != "none" || len(c.RedirectURIs) == 0 || len(c.RedirectURIs) > 16 {
		return ErrInvalidClient
	}
	if c.Name == "" {
		c.Name = "MCP client"
	}
	if strings.TrimSpace(c.Name) == "" || len(c.Name) > 128 || strings.ContainsFunc(c.Name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return ErrInvalidClient
	}
	if len(c.GrantTypes) > 0 && !slices.Contains(c.GrantTypes, "authorization_code") {
		return ErrInvalidClient
	}
	for _, grant := range c.GrantTypes {
		if grant != "authorization_code" && grant != "refresh_token" {
			return ErrInvalidClient
		}
	}
	if len(c.ResponseTypes) > 0 && !slices.Equal(c.ResponseTypes, []string{"code"}) {
		return ErrInvalidClient
	}
	for _, raw := range c.RedirectURIs {
		if _, err := callback(raw); err != nil {
			return ErrInvalidClient
		}
	}
	c.AuthMethod = "none"
	c.ResponseTypes = []string{"code"}
	c.GrantTypes = []string{"authorization_code", "refresh_token"}
	return nil
}

func callback(raw string) (*url.URL, error) {
	if len(raw) > 2048 || strings.ContainsAny(raw, "#\\ ") || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, ErrInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" && (u.Scheme != "http" || !loopback(u)) || u.User != nil || u.Host == "" || u.Opaque != "" {
		return nil, ErrInvalid
	}
	// Use the same host and port syntax as an installation URL, including
	// bracketed IPv6. Preserve the callback path and query byte for byte.
	if _, err := config.ParseInstallationWebURL(u.Scheme + "://" + u.Host); err != nil {
		return nil, ErrInvalid
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, ErrInvalid
	}
	for name := range params {
		switch strings.ToLower(name) {
		case "code", "state", "iss", "error", "error_description", "error_uri":
			return nil, ErrInvalid
		}
	}
	return u, nil
}

func (c Client) allowsRedirect(raw string) bool {
	u, err := callback(raw)
	if err != nil {
		return false
	}
	if slices.Contains(c.RedirectURIs, raw) {
		return true
	}
	// RFC 8252 allows an ephemeral loopback port. Never vary the host,
	// callback path, encoding, or any registered query parameters.
	if u.Scheme != "http" || !loopback(u) || u.Port() == "" {
		return false
	}
	for _, registered := range c.RedirectURIs {
		base, err := callback(registered)
		if err == nil && base.Hostname() == u.Hostname() &&
			strings.Replace(registered, "://"+base.Host, "://"+u.Host, 1) == raw {
			return true
		}
	}
	return false
}

func (s *Service) Register(ctx context.Context, settings Settings, c Client) (Client, error) {
	if c.ID != "" || c.validate() != nil {
		return Client{}, ErrInvalidClient
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Client{}, err
	}
	defer tx.Rollback()
	if err := lockSettings(ctx, tx, settings); err != nil {
		return Client{}, err
	}

	c.ID = "mcp_" + secrets.RandomHex(24)
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return Client{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_oauth_clients(client_id,client_name,redirect_uris,expires_at)
VALUES ($1,$2,$3,now()+interval '24 hours')`, c.ID, c.Name, string(uris)); err != nil {
		return Client{}, err
	}
	return c, tx.Commit()
}

func (s *Service) client(ctx context.Context, id string) (Client, error) {
	if registration(id) == "cimd" {
		return s.fetchMetadata(ctx, id)
	}
	c := Client{ID: id}
	var uris []byte
	err := s.db.QueryRowContext(ctx, `SELECT client_name,redirect_uris FROM mcp_oauth_clients
WHERE client_id=$1 AND expires_at>now()`, id).Scan(&c.Name, &uris)
	if err == sql.ErrNoRows {
		return Client{}, ErrInvalidClient
	}
	if err != nil {
		return Client{}, err
	}
	if err := json.Unmarshal(uris, &c.RedirectURIs); err != nil {
		return Client{}, err
	}
	return c, nil
}

func metadataURL(id string) (*url.URL, error) {
	u, err := config.ParseInstallationWebURL(id)
	if err != nil || u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") ||
		!strings.HasPrefix(id, "https://") || u.Path == "" || u.Path == "/" || strings.ContainsAny(id, " \r\n\t") {
		return nil, ErrInvalidClient
	}
	host := strings.ToLower(u.Hostname())
	_, icann := publicsuffix.PublicSuffix(host[strings.LastIndexByte(host, '.')+1:])
	if _, err := publicsuffix.EffectiveTLDPlusOne(host); err != nil || !icann || net.ParseIP(host) != nil {
		return nil, ErrInvalidClient
	}
	return u, nil
}

// Only these exact, public client documents can go through an operator's
// HTTPS proxy. A client-supplied origin, alternate path or query must never
// control a proxy request. The same response, ID and redirect checks apply.
func proxyMetadataURL(id string) string {
	const codex = "https://chatgpt.com/oauth/codex/client.json"
	const claude = "https://claude.ai/oauth/claude-code-client-metadata"
	switch id {
	case codex:
		return codex
	case claude:
		return claude
	}
	return ""
}

// Do not forward cookies or bearer credentials. For arbitrary client IDs,
// validate every DNS answer and pin the public addresses on the direct dial.
func (s *Service) fetchMetadata(ctx context.Context, id string) (Client, error) {
	original, err := metadataURL(id)
	if err != nil {
		return Client{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if fixed := proxyMetadataURL(id); fixed != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fixed, nil)
		if err != nil {
			return Client{}, ErrInvalidClient
		}
		transport := &http.Transport{DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10}
		if s.cimdProxy != nil {
			cfg, err := s.cimdProxy(ctx)
			if err != nil {
				return Client{}, err
			}
			if cfg.Configured() {
				client, closeIdle, err := cfg.Client(&http.Client{Transport: transport})
				if err != nil {
					return Client{}, err
				}
				defer closeIdle()
				return readMetadata(req, fixed, client.Transport)
			}
		}
		proxy, err := http.ProxyFromEnvironment(req)
		if err != nil {
			return Client{}, ErrInvalidClient
		}
		if proxy != nil {
			transport.Proxy = http.ProxyURL(proxy)
			return readMetadata(req, fixed, transport)
		}
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", original.Hostname()+".")
	if err != nil {
		return Client{}, ErrInvalidClient
	}
	req, transport, err := pinnedMetadataRequest(ctx, original, ips)
	if err != nil {
		return Client{}, err
	}
	return readMetadata(req, id, transport)
}

// Construct the connection authority exclusively from a validated IP. Keep
// the original DNS name for HTTP virtual hosting and certificate validation.
// Even a path starting with two slashes cannot replace the authority.
func pinnedMetadataRequest(ctx context.Context, original *url.URL, ips []netip.Addr) (*http.Request, *http.Transport, error) {
	transport, err := metadataTransport(ips)
	if err != nil {
		return nil, nil, err
	}
	transport.TLSClientConfig = &tls.Config{ServerName: original.Hostname(), MinVersion: tls.VersionTLS12}
	authority := net.JoinHostPort(ips[0].String(), "443")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+authority, nil)
	if err != nil {
		return nil, nil, ErrInvalidClient
	}
	req.Host = original.Host
	req.URL.Path, req.URL.RawPath = original.Path, original.RawPath
	return req, transport, nil
}

func metadataTransport(ips []netip.Addr) (*http.Transport, error) {
	if len(ips) == 0 {
		return nil, ErrInvalidClient
	}
	for _, ip := range ips {
		if !publicnet.AllowedIP(ip) {
			return nil, ErrInvalidClient
		}
	}
	return &http.Transport{
		DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: 2 * time.Second}
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), "443"))
				if err == nil {
					return conn, nil
				}
			}
			return nil, ErrInvalidClient
		},
	}, nil
}

func readMetadata(req *http.Request, id string, transport http.RoundTripper) (Client, error) {
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return Client{}, ErrInvalidClient
	}
	defer resp.Body.Close()
	return parseMetadata(id, resp)
}

func parseMetadata(id string, resp *http.Response) (Client, error) {
	contentType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || err != nil || contentType != "application/json" {
		return Client{}, ErrInvalidClient
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return Client{}, ErrInvalidClient
	}

	var c Client
	if json.Unmarshal(body, &c) != nil || c.ID != id || c.Name == "" || c.validate() != nil {
		return Client{}, ErrInvalidClient
	}
	return c, nil
}
