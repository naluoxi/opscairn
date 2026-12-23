package operation

import (
	"context"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

// A query has a one-shot execution record, but no reusable session handle. Its
// physical connection is created and closed by QueryReadOnly, independently of
// every execute session and its uncommitted transaction.
func (s *ExecutionService) newQuerySession(ctx context.Context, owner executionOwner, request ExecutionRequest) (*managedExecution, error) {
	if request.DatabaseID <= 0 || strings.TrimSpace(request.SQL) == "" || request.SessionID != 0 || request.Transport != "" || request.HostID != 0 || request.ConnectionID != 0 || request.CWD != "" || request.Command != "" {
		return nil, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	binding := executionBinding{ExecutionSessionView: ExecutionSessionView{
		ID: s.ids.NewID(), Transport: "database", State: "active", Revision: 1,
		Resource: ResourceRef{Kind: "database", ID: request.DatabaseID},
	}}
	if err := s.checkOwner(ctx, owner, binding); err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT name,version,engine FROM database_connections WHERE id=$1 AND NOT archived", request.DatabaseID).Scan(&binding.Name, &binding.DatabaseVersion, &binding.DatabaseEngine); err != nil {
		return nil, authz.ErrNotFound
	}
	return &managedExecution{
		owner: owner.actor.ID, login: owner.login(), conversation: owner.conversation, direct: owner.direct,
		binding: binding, touched: time.Now(),
	}, nil
}
