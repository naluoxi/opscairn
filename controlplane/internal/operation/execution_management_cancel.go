package operation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

func (s *ExecutionService) cancelHostManagement(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) (bool, error) {
	return s.cancelHostManagementFor(ctx, panelOwner(actor, token, conversation), id)
}

func (s *ExecutionService) cancelHostManagementFor(ctx context.Context, owner executionOwner, id idgen.ID) (bool, error) {
	actor := owner.actor
	var action, status string
	var encrypted []byte
	err := s.db.QueryRowContext(ctx, `SELECT action,status,encrypted_request FROM execution_operations
WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND conversation_id IS NOT DISTINCT FROM $4 AND undo_of_operation_id IS NULL`, id, actor.ID, owner.login(), owner.conversationID()).Scan(&action, &status, &encrypted)
	if err != nil || !hostManagementAction(action) {
		return false, nil
	}
	plain, err := s.vault.Open(operationAAD(id), encrypted)
	if err != nil {
		return true, err
	}
	defer clear(plain)
	var sealed sealedExecution
	if json.Unmarshal(plain, &sealed) != nil {
		return true, ErrExecution
	}
	if err := s.checkOwner(ctx, owner.withScope(directScope(action)), sealed.Binding); err != nil {
		return true, err
	}
	if status != "running" && status != "unknown" {
		return true, nil
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "execution.cancel.requested", fmt.Sprint(id), auth.UserAudit(actor.ID, "requested", "management")); err != nil {
		return true, err
	}
	_, err = s.hub.ExchangeExecution(ctx, sealed.Binding.AgentID, execution.Request{Action: "manage_cancel", Instance: sealed.Binding.Instance, Session: sealed.Binding.RemoteID, Management: &execution.ManagementRequest{ID: fmt.Sprint(id)}})
	return true, err
}

func (s *ExecutionService) cancelConversationManagement(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM execution_operations WHERE user_id=$1 AND session_hash=$2 AND conversation_id=$3
AND status IN ('running','unknown') AND action IN ('read_file','edit_file') AND undo_of_operation_id IS NULL`, actor.ID, secrets.Hash(token), conversation)
	if err != nil {
		return err
	}
	var ids []idgen.ID
	for rows.Next() {
		var id idgen.ID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.cancelHostManagement(ctx, actor, token, conversation, id); err != nil {
			return err
		}
	}
	return nil
}
