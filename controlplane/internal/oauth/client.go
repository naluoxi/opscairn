package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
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
	LogoURI       string   `json:"-"` // Only CIMD supplies an optional logo. Never echo it in registration.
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

func (s *Service) fetchMetadata(ctx context.Context, id string) (Client, error) {
	if _, err := metadataURL(id); err != nil {
		return Client{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	resp, err := s.fetchPublic(ctx, id, "application/json")
	if err != nil {
		return Client{}, err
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

	var doc struct {
		Client
		LogoURI json.RawMessage `json:"logo_uri"`
		LogoURL json.RawMessage `json:"logo_url"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.ID != id || doc.Name == "" || doc.validate() != nil {
		return Client{}, ErrInvalidClient
	}
	// A missing or malformed optional image must not break client sign-in.
	var logo string
	if doc.LogoURI == nil {
		doc.LogoURI = doc.LogoURL
	}
	if json.Unmarshal(doc.LogoURI, &logo) == nil {
		if _, err := publicURL(logo); err == nil {
			doc.Client.LogoURI = logo
		}
	}
	return doc.Client, nil
}
