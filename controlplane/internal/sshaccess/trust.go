package sshaccess

import (
	"context"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/servertrust"
)

func sshReviewBinding(actor *auth.User, host, connection idgen.ID) string {
	return fmt.Sprintf("ssh:%d:%d:%d", actor.ID, host, connection)
}

// ReviewHostKey observes a saved endpoint without sending login credentials.
// Only administrators receive an expiring confirmation bound to that revision.
func (s *Service) ReviewHostKey(ctx context.Context, actor *auth.User, host, connection idgen.ID) (servertrust.Review, error) {
	if err := s.authorize(ctx, actor, host, authz.ManageSSH); err != nil {
		return servertrust.Review{}, err
	}
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	var review servertrust.Review
	var algorithm string
	err := s.db.QueryRowContext(ctx, `SELECT address,port,host_key_sha256,host_key_algorithm,trust_version::text
FROM ssh_connections WHERE id=$1 AND host_id=$2`, connection, host).Scan(&review.Address, &review.Port, &review.Previous, &algorithm, &review.Revision)
	if err != nil {
		return servertrust.Review{}, ErrNotFound
	}
	path := gateway.Path{}
	if s.gateway != nil {
		path, err = s.gateway.Get(ctx, "ssh", connection)
		if err != nil {
			return servertrust.Review{}, err
		}
	}
	review.Route, err = servertrust.Route(ctx, s.db, int64(path.SSH), int64(path.Agent), false)
	if err != nil {
		return servertrust.Review{}, err
	}
	observed, err := s.probePath(ctx, actor, path, review.Address, review.Port, algorithm)
	if err != nil {
		return servertrust.Review{}, err
	}
	review.Observed, review.Algorithm = observed.SHA256, observed.Algorithm
	return servertrust.Seal(s.vault, sshReviewBinding(actor, host, connection), review)
}
