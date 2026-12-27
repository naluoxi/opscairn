package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Opening creates only an idle transport. Persist its identity first so
// even an interrupted open cannot be mistaken for an existing session.
func (s *ExecutionService) openDirect(ctx context.Context, owner executionOwner, item *managedExecution, action string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkDirectAdmission(ctx, tx, owner, item.binding, action); err != nil {
		return err
	}
	if err := s.insertSessionFor(ctx, tx, owner, item.binding); err != nil {
		return err
	}
	detail := bindingAudit(auth.UserAudit(owner.actor.ID, "requested", fmt.Sprint(owner.direct.CallID)), item.binding)
	if err := s.audit.AuditEventInTx(ctx, tx, owner.actor.Username, "execution.session.opening", fmt.Sprint(item.binding.ID), detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := s.checkOwner(ctx, owner, item.binding); err != nil {
		return err
	}
	return s.openTransport(ctx, owner.actor, "", item, "")
}

// Serialize the unresolved-operation check with the durable dispatch record.
// A duplicate call ID cannot cause a second command, even after a restart.
func (s *ExecutionService) admitDirect(ctx context.Context, owner executionOwner, sealed sealedExecution) error {
	b, d := sealed.Binding, owner.direct
	if err := s.checkOwner(ctx, owner, b); err != nil {
		return err
	}
	plain, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	defer clear(plain)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkDirectAdmission(ctx, tx, owner, b, sealed.Action); err != nil {
		return err
	}
	if sealed.Action == "query_sql" {
		if err := s.insertSessionFor(ctx, tx, owner, b); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO execution_operations
(id,user_id,session_hash,direct_work_id,execution_session_id,action,encrypted_request,request_sha256,
session_revision,requires_approval,mandatory,reason,decision,status,started_at,expires_at)
SELECT $1,$2,$3,$4,id,$6,$7,$8,revision,false,false,'','allowed','running',now(),now()
FROM execution_sessions WHERE id=$5 AND user_id=$2 AND session_hash=$3 AND conversation_id IS NULL
AND revision=$9 AND state IN ('active','lost') AND resource_kind=$10 AND resource_id=$11`,
		d.CallID, owner.actor.ID, owner.login(), d.WorkID, b.ID, sealed.Action, s.vault.Seal(operationAAD(d.CallID), plain), digestExecution(plain), b.Revision, b.Resource.Kind, b.Resource.ID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrExecution
	}
	detail := BindExecutionAudit(auth.UserAudit(owner.actor.ID, "dispatched", ""), d.CallID, 0)
	if err := s.audit.AuditEventInTx(ctx, tx, owner.actor.Username, "execution.dispatched", fmt.Sprint(d.CallID), bindingAudit(detail, b)); err != nil {
		return err
	}
	return tx.Commit()
}

// Check before opening any new transport, then again in the final transaction.
// Existing session and transport bindings are never replaced to retry a call.
func checkDirectAdmission(ctx context.Context, tx *sql.Tx, owner executionOwner, b executionBinding, action string) error {
	d := owner.direct
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, fmt.Sprintf("execution:direct:%d", d.WorkID)); err != nil {
		return err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM execution_operations WHERE id=$1)", d.CallID).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate {
		return executionFailure("execution_already_dispatched", "该调用已经派发，请检查原有记录")
	}
	if action != "get_execution_status" && action != "get_database_session_context" && action != "close_execution_session" {
		var blocked bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_operations o
JOIN execution_sessions s ON s.id=o.execution_session_id
WHERE o.direct_work_id=$1 AND o.user_id=$2 AND o.session_hash=$3 AND o.status IN ('running','unknown')
AND o.action NOT IN ('get_execution_status','get_database_session_context','close_execution_session')
AND s.resource_kind=$4 AND s.resource_id=$5)`, d.WorkID, owner.actor.ID, owner.login(), b.Resource.Kind, b.Resource.ID).Scan(&blocked)
		if err != nil {
			return err
		}
		if blocked {
			return executionFailure("execution_previous_unresolved", "请先核实该资源上一个任务的结果，或取消仍在运行的任务")
		}
	}
	return nil
}

func directUnknown(id idgen.ID, b executionBinding) ExecutionOutcome {
	data, _ := json.Marshal(map[string]any{"session": b.ExecutionSessionView, "execution_id": id, "status": "unknown", "outcome_known": false, "code": "outcome_unknown"})
	return ExecutionOutcome{Refs: []ResourceRef{b.Resource}, Data: data, Failed: true, Stop: true}
}
