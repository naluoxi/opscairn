package personalspace

import (
	"context"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
)

// DesktopPath only selects the current authenticated user's files.
func (s *Service) DesktopPath(ctx context.Context, actor *auth.User) (string, error) {
	if actor == nil {
		return "", authz.ErrDenied
	}
	if _, err := s.Ensure(ctx, actor, actor.ID); err != nil {
		return "", err
	}
	local, ok := s.owner.(interface {
		DesktopPath(context.Context, string) (string, error)
	})
	if !ok {
		return "", spaceowner.ErrStorageUnavailable
	}
	return local.DesktopPath(ctx, userKey(actor.ID))
}
