package servertrust

import (
	"context"
	"database/sql"
	"fmt"
)

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Route binds a review to the identity of its referenced gateway. Final checks
// take row locks, so a gateway edit cannot commit between the check and trust.
func Route(ctx context.Context, query queryer, sshID, agentHost int64, lock bool) (string, error) {
	suffix := ""
	if lock {
		suffix = " FOR SHARE"
	}
	if sshID != 0 {
		var address, revision, fingerprint string
		var port int
		err := query.QueryRowContext(ctx, `SELECT address,port,trust_version::text,host_key_sha256 FROM ssh_connections WHERE id=$1`+suffix, sshID).Scan(&address, &port, &revision, &fingerprint)
		return fmt.Sprintf("ssh:%d:%s:%d:%s:%s", sshID, address, port, revision, fingerprint), err
	}
	if agentHost != 0 {
		var agent string
		err := query.QueryRowContext(ctx, `SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NULL`+suffix, agentHost).Scan(&agent)
		return fmt.Sprintf("agent:%d:%s", agentHost, agent), err
	}
	return "direct", nil
}
