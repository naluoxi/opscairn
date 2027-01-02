package dbworkspace

import (
	"context"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// directGrant is bound by Operation to a single actor, grant, workspace,
// scope and resource. Only the verifier is retained, never a bearer token.
// Keep it behind a pointer so Connection stays comparable.
type directGrant struct {
	check func(context.Context) error
}

func (c *Connection) bindExecution(token string, grant *directGrant, write bool) {
	c.direct = grant
	c.executeAccess = write
	if grant == nil && token != "" {
		c.sessionHash = secrets.Hash(token)
	}
}

// validConnection is also called on JDBC gateway dials, including sockets
// opened after the initial connection.
func (s *Service) validConnection(ctx context.Context, actor *auth.User, c Connection) bool {
	if actor == nil {
		return false
	}
	if c.conversation != 0 {
		var valid bool
		err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ai_conversations a JOIN users u ON u.id=a.user_id JOIN sessions l ON l.user_id=u.id JOIN database_connections d ON d.id=$3 AND d.version=$4 AND NOT d.archived WHERE a.id=$1 AND a.user_id=$2 AND NOT a.archived AND u.enabled AND l.revoked_at IS NULL AND l.expires_at>now())`, c.conversation, actor.ID, c.ID, c.Version).Scan(&valid)
		return err == nil && valid && s.authorize(ctx, actor, c.ID, c.executeAccess) == nil
	}
	if c.direct == nil {
		return c.sessionHash != "" && s.valid(ctx, actor, c.ID, c.Version, c.sessionHash, c.executeAccess)
	}
	if c.actor == nil || actor.ID != c.actor.ID || c.direct.check == nil || c.direct.check(ctx) != nil || s.authorize(ctx, actor, c.ID, c.executeAccess) != nil {
		return false
	}
	var valid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM database_connections
	    WHERE id=$1 AND version=$2 AND NOT archived)`, c.ID, c.Version).Scan(&valid)
	return err == nil && valid
}
