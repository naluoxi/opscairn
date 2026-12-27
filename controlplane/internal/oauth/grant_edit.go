package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type GrantPermissions struct {
	Scopes       []string
	AllResources bool
	HostIDs      []idgen.ID
	DatabaseIDs  []idgen.ID
}

func (g Grant) Permissions() GrantPermissions {
	return GrantPermissions{
		Scopes: g.Scopes, AllResources: g.AllResources, HostIDs: g.HostIDs, DatabaseIDs: g.DatabaseIDs,
	}
}

func (p GrantPermissions) Matches(g Grant) bool {
	return p.AllResources == g.AllResources && slices.Equal(p.Scopes, g.Scopes) &&
		slices.Equal(p.HostIDs, g.HostIDs) && slices.Equal(p.DatabaseIDs, g.DatabaseIDs)
}

// Validated selections contain no duplicates. Compare membership as well as
// size so replacing one resource with another is a real change.
func sameSelection[T comparable](current, next []T) bool {
	if len(current) != len(next) {
		return false
	}
	for _, item := range next {
		if !slices.Contains(current, item) {
			return false
		}
	}
	return true
}

// Serialize edits with token exchange, credential issuance and revocation.
// Pending authorization codes can be revoked but never edited or renewed.
func lockIssuedApp(ctx context.Context, tx *sql.Tx, actor *auth.User, id idgen.ID) (AuthorizedApp, error) {
	return scanApp(tx.QueryRowContext(ctx, selectApp+
		" AND g.id=$2 AND g.issued_at IS NOT NULL FOR SHARE OF u FOR UPDATE OF g", actor.ID, id))
}

func (s *Service) UpdateGrantPermissions(ctx context.Context, actor *auth.User, id idgen.ID, previous, next GrantPermissions) (AuthorizedApp, error) {
	if actor == nil || actor.ID <= 0 {
		return AuthorizedApp{}, authz.ErrDenied
	}
	if err := s.checkPermissions(ctx, actor, next); err != nil {
		return AuthorizedApp{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AuthorizedApp{}, err
	}
	defer tx.Rollback()
	app, err := lockIssuedApp(ctx, tx, actor, id)
	if err != nil {
		return AuthorizedApp{}, err
	}
	if app.Actor.Role != "admin" && slices.ContainsFunc(next.Scopes, adminScope) {
		return AuthorizedApp{}, authz.ErrDenied
	}
	if !previous.Matches(app.Grant) {
		return AuthorizedApp{}, ErrConflict
	}
	hostsChanged := next.AllResources != app.AllResources || !sameSelection(app.HostIDs, next.HostIDs)
	if !hostsChanged && sameSelection(app.Scopes, next.Scopes) && sameSelection(app.DatabaseIDs, next.DatabaseIDs) {
		return app, nil
	}

	hosts, _ := json.Marshal(append([]idgen.ID{}, next.HostIDs...))
	dbs, _ := json.Marshal(append([]idgen.ID{}, next.DatabaseIDs...))
	result, err := tx.ExecContext(ctx, `UPDATE mcp_grants SET scopes=$2,all_resources=$3,host_ids=$4,database_ids=$5
WHERE id=$1 AND expires_at>clock_timestamp()`, id, strings.Join(next.Scopes, " "), next.AllResources, string(hosts), string(dbs))
	if err != nil {
		return AuthorizedApp{}, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return AuthorizedApp{}, err
	} else if n == 0 {
		return AuthorizedApp{}, ErrInvalidGrant
	}
	change := fmt.Sprintf("scopes=%s -> %s all_resources=%t -> %t hosts=%d -> %d databases=%d -> %d",
		strings.Join(app.Scopes, " "), strings.Join(next.Scopes, " "), app.AllResources, next.AllResources,
		len(app.HostIDs), len(next.HostIDs), len(app.DatabaseIDs), len(next.DatabaseIDs))
	if err := s.auditGrant(ctx, tx, app.Grant, "mcp.grant.permissions", change); err != nil {
		return AuthorizedApp{}, err
	}
	// Permanently retire excluded certificates. Restoring a scope or host
	// later must not bring a previously invalidated SSH credential back.
	keepSSH := slices.Contains(next.Scopes, SSHCertificateScope)
	recheckSSH := app.HasScope(SSHCertificateScope) && (!keepSSH || hostsChanged)
	if recheckSSH {
		if _, err := tx.ExecContext(ctx, `UPDATE ssh_gateway_certificates SET revoked_at=clock_timestamp()
WHERE grant_id=$1 AND revoked_at IS NULL AND expires_at>clock_timestamp()
AND NOT ($2 AND ($3 OR $4::jsonb ? host_id::text))`, id, keepSSH, next.AllResources, string(hosts)); err != nil {
			return AuthorizedApp{}, err
		}
	}
	app.Scopes, app.AllResources = next.Scopes, next.AllResources
	app.HostIDs, app.DatabaseIDs = next.HostIDs, next.DatabaseIDs
	if recheckSSH {
		return app, s.commitRevocation(tx, 0)
	}
	return app, tx.Commit()
}

func (s *Service) RenewGrant(ctx context.Context, actor *auth.User, id idgen.ID, previous, expires time.Time) (AuthorizedApp, error) {
	if actor == nil || actor.ID <= 0 {
		return AuthorizedApp{}, authz.ErrDenied
	}
	if previous.IsZero() || expires.After(MaxGrantExpiry(time.Now())) {
		return AuthorizedApp{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AuthorizedApp{}, err
	}
	defer tx.Rollback()
	app, err := lockIssuedApp(ctx, tx, actor, id)
	if err != nil {
		return AuthorizedApp{}, err
	}
	if !app.ExpiresAt.Equal(previous) {
		return AuthorizedApp{}, ErrConflict
	}
	if !expires.Truncate(time.Microsecond).After(app.ExpiresAt) {
		return AuthorizedApp{}, ErrInvalid
	}
	if app.Registration == "dcr" {
		result, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_clients SET expires_at=GREATEST(expires_at,$2::timestamptz)
WHERE client_id=$1 AND expires_at>clock_timestamp()`, app.ClientID, expires)
		if err != nil {
			return AuthorizedApp{}, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return AuthorizedApp{}, err
		} else if n == 0 {
			return AuthorizedApp{}, ErrInvalidGrant
		}
	}
	// Keep spent refresh hashes for replay detection for the whole extended
	// lifetime. Never revive expired credentials or extend a short access token.
	var current bool
	err = tx.QueryRowContext(ctx, `WITH extended AS (
    UPDATE mcp_oauth_tokens SET expires_at=$2 WHERE grant_id=$1 AND kind='refresh'
    AND expires_at>clock_timestamp() RETURNING spent_at
) SELECT EXISTS(SELECT 1 FROM extended WHERE spent_at IS NULL)`, id, expires).Scan(&current)
	if err != nil {
		return AuthorizedApp{}, err
	}
	if !current {
		return AuthorizedApp{}, ErrInvalidGrant
	}
	// Recheck the old deadline after waiting for every row lock, including
	// the shared DCR registration. Transaction now() may be stale by then.
	err = tx.QueryRowContext(ctx, `UPDATE mcp_grants SET expires_at=$2
WHERE id=$1 AND expires_at>clock_timestamp() RETURNING expires_at`, id, expires).Scan(&app.ExpiresAt)
	if err == sql.ErrNoRows {
		return AuthorizedApp{}, ErrInvalidGrant
	}
	if err != nil {
		return AuthorizedApp{}, err
	}
	if err := s.auditGrant(ctx, tx, app.Grant, "mcp.grant.renew", "previous_expires_at="+previous.UTC().Format(time.RFC3339Nano)); err != nil {
		return AuthorizedApp{}, err
	}
	return app, tx.Commit()
}
