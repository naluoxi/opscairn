// Package oauth issues and validates MCP-specific credentials independently
// of Panel logins. A grant restricts, but never replaces, the user's live ACL.
package oauth

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/iconcache"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

const ResourcePath = "/api/mcp"

var (
	ErrInvalid       = errors.New("invalid_request")
	ErrInvalidGrant  = errors.New("invalid_grant")
	ErrInvalidScope  = errors.New("invalid_scope")
	ErrInvalidTarget = errors.New("invalid_target")
	ErrInvalidClient = errors.New("invalid_client")
	ErrExpired       = errors.New("request_expired")
	ErrConflict      = errors.New("conflict")
	ErrOrigin        = errors.New("invalid_origin")
	ErrDisabled      = errors.New("mcp_disabled")
)

const (
	SSHCertificateScope    = "ssh.certificates"
	AssetsCreateScope      = "assets.create"
	DatabaseCreateScope    = "database.create"
	CredentialsManageScope = "credentials.manage"
)

var scopes = []string{
	"monitor", "shell", "files.read", "files.write", "database.read", "database.write", "memory", "alerts",
	SSHCertificateScope, AssetsCreateScope, DatabaseCreateScope, CredentialsManageScope,
}

func Scopes() []string { return slices.Clone(scopes) }

func adminScope(scope string) bool {
	return scope == AssetsCreateScope || scope == DatabaseCreateScope || scope == CredentialsManageScope
}

// ScopesFor limits Panel consent and editing to the owner's role. Protocol
// metadata advertises the full set without assuming a logged-in user.
func ScopesFor(actor *auth.User) []string {
	if actor == nil || actor.Role != "admin" {
		return slices.DeleteFunc(Scopes(), adminScope)
	}
	return Scopes()
}

type Service struct {
	db          *sql.DB
	ids         *idgen.Generator
	audit       *auth.Service
	access      *authz.Service
	afterRevoke func(idgen.ID)
	logos       *iconcache.Cache
	cimdProxy   func(context.Context) (outboundproxy.Config, error)
}

// WithGrantRevocation registers a local consumer before serving requests.
// A nonzero ID revokes a whole grant. Zero asks consumers to recheck live
// permissions after a partial restriction or a global settings change.
func (s *Service) WithGrantRevocation(notify func(idgen.ID)) *Service {
	s.afterRevoke = notify
	return s
}

func (s *Service) commitRevocation(tx *sql.Tx, grant idgen.ID) error {
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.afterRevoke != nil {
		s.afterRevoke(grant)
	}
	return nil
}

func (s *Service) WithCIMDProxy(load func(context.Context) (outboundproxy.Config, error)) *Service {
	s.cimdProxy = load
	return s
}

func New(db *sql.DB, ids *idgen.Generator, audit *auth.Service, access *authz.Service) *Service {
	s := &Service{db: db, ids: ids, audit: audit, access: access}
	s.logos = iconcache.New(context.Background(), 64<<10, iconcache.FetchLimit, s.fetchLogo)
	return s
}

type Settings struct {
	Enabled bool       `json:"enabled"`
	Origin  string     `json:"origin"`
	Version idgen.Long `json:"version"`
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	var v Settings
	err := s.db.QueryRowContext(ctx, "SELECT enabled,origin,version FROM mcp_settings WHERE singleton").
		Scan(&v.Enabled, &v.Origin, &v.Version)
	return v, err
}

// MatchHost uses the configured public origin, including behind a TLS proxy.
// Forwarded headers and arbitrary request hosts must never become the issuer.
func (v Settings) MatchHost(host string) bool {
	scheme, authority, ok := strings.Cut(v.Origin, "://")
	if !v.Enabled || !ok || authority == "" || strings.Contains(host, "/") {
		return false
	}
	// Origin serialization omits the default port, but the HTTP Host field
	// may still include it. Validate the authority before normalizing.
	canonical, err := normalizeOrigin(scheme + "://" + host)
	return err == nil && canonical == v.Origin
}

func loopback(u *url.URL) bool {
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func normalizeOrigin(origin string) (string, error) {
	u, err := config.ParseInstallationWebURL(origin)
	if err != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" || (u.Scheme != "https" && !loopback(u)) {
		return "", ErrOrigin
	}
	host := strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		host = strings.TrimSuffix(host, ":"+u.Port())
	}
	return u.Scheme + "://" + host, nil
}

func (s *Service) AdminSettings(ctx context.Context, actor *auth.User) (Settings, error) {
	ok, err := s.access.IsAdmin(ctx, actor)
	if err != nil {
		return Settings{}, err
	}
	if !ok {
		return Settings{}, authz.ErrDenied
	}
	return s.Settings(ctx)
}

func (s *Service) SaveSettings(ctx context.Context, actor *auth.User, v Settings) (Settings, error) {
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	if v.Enabled || v.Origin != "" {
		v.Origin, err = normalizeOrigin(v.Origin)
		if err != nil {
			return Settings{}, err
		}
	}
	var old Settings
	if err := tx.QueryRowContext(ctx, "SELECT enabled,origin,version FROM mcp_settings WHERE singleton FOR UPDATE").
		Scan(&old.Enabled, &old.Origin, &old.Version); err != nil {
		return Settings{}, err
	}
	if old.Version != v.Version {
		return Settings{}, ErrConflict
	}
	if old == v {
		return v, nil
	}
	v.Version++
	if _, err := tx.ExecContext(ctx, "UPDATE mcp_settings SET enabled=$1,origin=$2,version=$3 WHERE singleton", v.Enabled, v.Origin, v.Version); err != nil {
		return Settings{}, err
	}
	// No prior grant or pending authorization is portable across issuers.
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_grants SET revoked_at=now() WHERE revoked_at IS NULL;
DELETE FROM mcp_oauth_tokens;
DELETE FROM mcp_oauth_requests;
DELETE FROM mcp_oauth_clients;`); err != nil {
		return Settings{}, err
	}
	detail := auth.UserAudit(actor.ID, "succeeded", "")
	detail.ResourceType = "system_setting"
	detail.Revision = v.Version
	if v.Enabled {
		detail.ChangeKind = "enabled"
	} else {
		detail.ChangeKind = "disabled"
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "mcp.settings.update", "mcp", detail); err != nil {
		return Settings{}, err
	}
	return v, s.commitRevocation(tx, 0)
}

// lockSettings serializes changes to credentials with administrative disable
// and origin changes, even when several Panel instances serve the same DB.
func lockSettings(ctx context.Context, tx *sql.Tx, v Settings) error {
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT enabled AND version=$1 AND origin=$2 FROM mcp_settings WHERE singleton FOR SHARE`,
		v.Version, v.Origin).Scan(&enabled)
	if err != nil {
		return err
	}
	if !enabled {
		return ErrDisabled
	}
	return nil
}

// Expire removes transient credentials even on installations where clients
// rarely reconnect. Grant IDs stay available for execution and audit records.
func (s *Service) Expire(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM mcp_oauth_requests WHERE expires_at<=now();
DELETE FROM mcp_oauth_clients WHERE expires_at<=now();
DELETE FROM mcp_oauth_tokens WHERE expires_at<=now();
DELETE FROM mcp_workspaces w USING mcp_grants g WHERE w.grant_id=g.id
 AND LEAST(g.revoked_at,g.expires_at)<now()-interval '1 day';
DELETE FROM mcp_grants WHERE issued_at IS NULL AND created_at < now()-interval '1 hour'`)
	return err
}

func (s *Service) RunCleanup(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			clean, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := s.Expire(clean); err != nil && ctx.Err() == nil {
				log.Print("[mcp] expired OAuth data cleanup failed")
			}
			cancel()
		case <-ctx.Done():
			return
		}
	}
}
