package operation

import (
	"context"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// ReviewTriggerOperation describes the recorded outcome that woke the assistant.
// It carries neither the completed operation's output nor its authorization.
type ReviewTriggerOperation struct {
	Action    string      `json:"action"`
	Status    string      `json:"status"`
	Resource  ResourceRef `json:"resource"`
	Transport string      `json:"transport"`
}

func (s *ExecutionService) reviewTriggerOperation(ctx context.Context, actor *auth.User, token string, conversation, operation idgen.ID) (*ReviewTriggerOperation, error) {
	var trigger ReviewTriggerOperation
	err := s.db.QueryRowContext(ctx, `SELECT o.action,o.status,e.resource_kind,e.resource_id,e.transport
FROM execution_operations o JOIN execution_sessions e
 ON e.id=o.execution_session_id AND e.user_id=o.user_id AND e.session_hash=o.session_hash
 AND e.conversation_id=o.conversation_id
WHERE o.id=$1 AND o.user_id=$2 AND o.session_hash=$3 AND o.conversation_id=$4
 AND o.decision='allowed' AND o.status IN ('completed','failed','unknown')`,
		operation, actor.ID, secrets.Hash(token), conversation).Scan(
		&trigger.Action, &trigger.Status, &trigger.Resource.Kind, &trigger.Resource.ID, &trigger.Transport)
	if err != nil {
		return nil, err
	}
	binding := executionBinding{ExecutionSessionView: ExecutionSessionView{Resource: trigger.Resource}}
	if err := s.resource(ctx, actor, token, binding); err != nil {
		return nil, err
	}
	return &trigger, nil
}
