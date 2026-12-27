package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

// Only a retained result for the exact Agent instance/session/sequence can
// reconcile an unknown command. This never sends a run request or infers the
// outcome of a database COMMIT from a replacement connection.
func (s *ExecutionService) reconcileAgent(ctx context.Context, actor *auth.User, binding executionBinding, result execution.Result) error {
	return s.reconcileAgentOutcome(ctx, actor, binding, result, false)
}

func (s *ExecutionService) reconcileAgentOutcome(ctx context.Context, actor *auth.User, binding executionBinding, result execution.Result, cancelled bool) error {
	if (!result.OutcomeKnown && !cancelled) || result.Sequence != binding.Sequence {
		return ErrOutcomeUnknown
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id, tool idgen.ID
	var ciphertext []byte
	err = tx.QueryRowContext(ctx, `SELECT id,encrypted_request,COALESCE(tool_id,0) FROM execution_operations
WHERE execution_session_id=$1 AND user_id=$2 AND action='execute_shell' AND status='unknown'
ORDER BY id DESC LIMIT 1 FOR UPDATE`, binding.ID, actor.ID).Scan(&id, &ciphertext, &tool)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	plain, err := s.vault.Open(operationAAD(id), ciphertext)
	if err != nil {
		return err
	}
	var original sealedExecution
	err = json.Unmarshal(plain, &original)
	clear(plain)
	if err != nil || original.Binding.Instance != binding.Instance || original.Binding.RemoteID != binding.RemoteID || original.Binding.Sequence+1 != result.Sequence {
		return ErrOutcomeUnknown
	}
	payload := shellGuardResult(result, original.Request.Command, original.DispatchCommand, original.GuardedCompound)
	payload["execution_id"], payload["running"], payload["recovered_after_disconnect"] = id, false, true
	if cancelled {
		payload["cancelled"] = true
	}
	status := "completed"
	if result.ExitCode != 0 || shellGuardFailed(payload) {
		status = "failed"
	}
	if cancelled {
		status = "cancelled"
	}
	payload["status"] = status
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE execution_operations SET status=$2,encrypted_result=$3,finished_at=now() WHERE id=$1 AND status='unknown'", id, status, s.vault.Seal("execution-result:"+fmt.Sprint(id), encoded)); err != nil {
		return err
	}
	detail := BindExecutionAudit(auth.CompletionAudit(actor.ID, status, "retained_agent_result"), id, tool)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.reconciled", fmt.Sprint(id), detail); err != nil {
		return err
	}
	return tx.Commit()
}
