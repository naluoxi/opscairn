package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// Grant describes an OAuth delegation. The resource selectors are an upper
// bound only. A caller must still check the actor's current resource rights.
type Grant struct {
	ID           idgen.ID   `json:"id"`
	Actor        *auth.User `json:"-"`
	ClientID     string     `json:"client_id"`
	ClientName   string     `json:"client_name"`
	Registration string     `json:"registration"`
	Scopes       []string   `json:"scopes"`
	AllResources bool       `json:"all_resources"`
	HostIDs      []idgen.ID `json:"host_ids"`
	DatabaseIDs  []idgen.ID `json:"database_ids"`
	CreatedAt    time.Time  `json:"created_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

func (g Grant) HasScope(scope string) bool {
	return slices.Contains(g.Scopes, scope) && (!adminScope(scope) || g.Actor != nil && g.Actor.Role == "admin")
}

func (g Grant) AllowsHost(id idgen.ID) bool {
	return id > 0 && (g.AllResources || slices.Contains(g.HostIDs, id))
}

func (g Grant) AllowsDatabase(id idgen.ID) bool {
	return id > 0 && (g.AllResources || slices.Contains(g.DatabaseIDs, id))
}

const activeGrant = `g.revoked_at IS NULL AND g.expires_at>now()
AND u.enabled AND u.removed_at IS NULL AND u.security_version=g.security_version
AND EXISTS(SELECT 1 FROM mcp_settings WHERE enabled)`

const grantColumns = `SELECT g.id,g.client_id,g.client_name,g.scopes,g.all_resources,g.host_ids,g.database_ids,
g.created_at,g.expires_at,g.last_used_at,u.id,u.username,u.nickname,u.role,u.enabled,u.created_at`
const grantFrom = `
FROM mcp_grants g JOIN users u ON u.id=g.user_id
WHERE ` + activeGrant

const selectGrant = grantColumns + grantFrom
const selectApp = grantColumns + ",g.note,g.issued_at IS NOT NULL" + grantFrom + visibleGrant

// Only the owner's settings view needs the note. Keep it off the grant
// returned by token validation and passed to MCP operations.
type AuthorizedApp struct {
	Grant
	Note   string `json:"note"`
	Issued bool   `json:"issued"`
}

func scanApp(row interface{ Scan(...any) error }) (AuthorizedApp, error) {
	var app AuthorizedApp
	var err error
	app.Grant, err = scanGrant(row, &app.Note, &app.Issued)
	return app, err
}

func scanGrant(row interface{ Scan(...any) error }, extra ...any) (Grant, error) {
	g := Grant{Actor: &auth.User{}}
	var scope string
	var hosts, databases []byte
	fields := []any{&g.ID, &g.ClientID, &g.ClientName, &scope, &g.AllResources, &hosts, &databases,
		&g.CreatedAt, &g.ExpiresAt, &g.LastUsedAt, &g.Actor.ID, &g.Actor.Username, &g.Actor.Nickname, &g.Actor.Role, &g.Actor.Enabled, &g.Actor.CreatedAt}
	err := row.Scan(append(fields, extra...)...)
	if err == sql.ErrNoRows {
		return Grant{}, ErrInvalidGrant
	}
	if err != nil {
		return Grant{}, err
	}
	if err := json.Unmarshal(hosts, &g.HostIDs); err != nil {
		return Grant{}, err
	}
	if err := json.Unmarshal(databases, &g.DatabaseIDs); err != nil {
		return Grant{}, err
	}
	g.Scopes = strings.Fields(scope)
	// Roles can change without invalidating an otherwise active grant.
	if g.Actor.Role != "admin" {
		g.Scopes = slices.DeleteFunc(g.Scopes, adminScope)
	}
	g.Registration = registration(g.ClientID)
	return g, nil
}

// Validate checks the bearer credential on every request, including when a
// transport session already exists.
func (s *Service) Validate(ctx context.Context, rawToken string) (Grant, error) {
	if len(rawToken) != 64 {
		return Grant{}, ErrInvalidGrant
	}
	g, err := scanGrant(s.db.QueryRowContext(ctx, selectGrant+` AND g.issued_at IS NOT NULL AND g.id=(
SELECT grant_id FROM mcp_oauth_tokens WHERE token_hash=$1 AND kind='access' AND expires_at>now() AND spent_at IS NULL)`, secrets.Hash(rawToken)))
	if err != nil {
		return Grant{}, err
	}
	if g.LastUsedAt == nil || time.Since(*g.LastUsedAt) >= time.Minute {
		if _, err := s.db.ExecContext(ctx, `UPDATE mcp_grants SET last_used_at=now() WHERE id=$1 AND revoked_at IS NULL`, g.ID); err != nil {
			return Grant{}, err
		}
	}
	return g, nil
}

// Check revalidates a server-owned operation that can outlive an individual
// access token. Never accept a caller-supplied grant ID in lieu of Validate.
func (s *Service) Check(ctx context.Context, id idgen.ID) (Grant, error) {
	return scanGrant(s.db.QueryRowContext(ctx, selectGrant+" AND g.issued_at IS NOT NULL AND g.id=$1", id))
}

const visibleGrant = ` AND g.user_id=$1 AND (g.issued_at IS NOT NULL
OR EXISTS(SELECT 1 FROM mcp_oauth_tokens t WHERE t.grant_id=g.id AND t.kind='code' AND t.expires_at>now()))`

func (s *Service) Grants(ctx context.Context, actor *auth.User) ([]AuthorizedApp, error) {
	rows, err := s.db.QueryContext(ctx, selectApp+` ORDER BY g.created_at DESC,g.id DESC`, actor.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AuthorizedApp{}
	for rows.Next() {
		app, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, app)
	}
	return items, rows.Err()
}

func validGrantNote(note string) bool {
	return utf8.ValidString(note) && utf8.RuneCountInString(note) <= 64 && !strings.ContainsFunc(note, unicode.IsControl)
}

// Compare under the row lock so another tab cannot silently overwrite an edit.
func (s *Service) UpdateGrantNote(ctx context.Context, actor *auth.User, id idgen.ID, previous, note string) (string, error) {
	if !validGrantNote(note) {
		return "", ErrInvalid
	}
	note = strings.TrimSpace(note)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	app, err := scanApp(tx.QueryRowContext(ctx, selectApp+" AND g.id=$2 FOR UPDATE OF g", actor.ID, id))
	if err != nil {
		return "", err
	}
	current, g := app.Note, app.Grant
	if current == note {
		return current, nil
	}
	if current != previous {
		return "", ErrConflict
	}
	if _, err := tx.ExecContext(ctx, "UPDATE mcp_grants SET note=$1 WHERE id=$2", note, g.ID); err != nil {
		return "", err
	}
	if err := s.auditGrant(ctx, tx, g, "mcp.grant.note", ""); err != nil {
		return "", err
	}
	return note, tx.Commit()
}

// Revoking a credential invalidates the whole family immediately. A stale
// token never becomes a Panel session and cannot revive an expired grant.
func (s *Service) revoke(ctx context.Context, tx *sql.Tx, g Grant, reason string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE mcp_grants SET revoked_at=now() WHERE id=$1", g.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM mcp_oauth_tokens WHERE grant_id=$1", g.ID); err != nil {
		return err
	}
	return s.auditGrant(ctx, tx, g, "mcp.grant.revoke", reason)
}

func (s *Service) auditGrant(ctx context.Context, tx *sql.Tx, g Grant, action, reason string) error {
	detail := auth.UserAudit(g.Actor.ID, "succeeded", reason)
	detail.ResourceType = "mcp_grant"
	detail.ResourceName = g.ClientName
	if action == "mcp.grant.renew" {
		detail.ExpiresAt = &g.ExpiresAt
	}
	return s.audit.AuditEventInTx(ctx, tx, g.Actor.Username, action, fmt.Sprint(g.ID), detail)
}

func (s *Service) RevokeGrant(ctx context.Context, actor *auth.User, id idgen.ID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	g, err := scanGrant(tx.QueryRowContext(ctx, selectGrant+" AND g.user_id=$1 AND g.id=$2 FOR UPDATE OF g", actor.ID, id))
	if err != nil {
		return err
	}
	if err := s.revoke(ctx, tx, g, "user"); err != nil {
		return err
	}
	return s.commitRevocation(tx, g.ID)
}

func (s *Service) RevokeToken(ctx context.Context, v Settings, clientID, token string) error {
	if token == "" {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockSettings(ctx, tx, v); err != nil {
		return err
	}
	g, err := scanGrant(tx.QueryRowContext(ctx, selectGrant+` AND ($1='' OR g.client_id=$1) AND g.id=(
SELECT grant_id FROM mcp_oauth_tokens WHERE token_hash=$2 AND kind IN ('access','refresh')
AND spent_at IS NULL AND expires_at>now()) FOR UPDATE OF g`, clientID, secrets.Hash(token)))
	if err == ErrInvalidGrant {
		return nil
	} // RFC 7009 also returns 200 for invalid tokens.
	if err != nil {
		return err
	}
	if err := s.revoke(ctx, tx, g, "client"); err != nil {
		return err
	}
	return s.commitRevocation(tx, g.ID)
}

// LockIssuedGrant rechecks an authenticated grant while issuing a derived
// credential. Hold the account and grant stable until the credential commits.
func LockIssuedGrant(ctx context.Context, tx *sql.Tx, grant Grant) (Grant, error) {
	if grant.ID <= 0 || grant.Actor == nil || grant.Actor.ID <= 0 {
		return Grant{}, ErrInvalidGrant
	}
	return scanGrant(tx.QueryRowContext(ctx, selectGrant+
		" AND g.issued_at IS NOT NULL AND g.id=$1 AND u.id=$2 FOR UPDATE OF u FOR SHARE OF g", grant.ID, grant.Actor.ID))
}

// CheckTx holds the live role and delegation stable while a resource is
// registered. Unlike credential issuance this needs no exclusive user lock.
func (s *Service) CheckTx(ctx context.Context, tx *sql.Tx, id idgen.ID) (Grant, error) {
	live, err := scanGrant(tx.QueryRowContext(ctx, selectGrant+" AND g.issued_at IS NOT NULL AND g.id=$1 FOR SHARE OF u,g", id))
	if err == nil && !live.ExpiresAt.After(time.Now()) {
		return Grant{}, ErrInvalidGrant
	}
	return live, err
}
