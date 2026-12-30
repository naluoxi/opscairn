package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func (s *ExecutionService) prepare(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, sealed sealedExecution, mode Mode, risk Risk, newSession bool) (ApprovalView, error) {
	view := ApprovalView{
		ID: s.ids.NewID(), ToolID: tool, SessionID: sealed.Binding.ID,
		Action: sealed.Action, Target: sealed.Binding.Name, Request: sealed.Request,
		Mode: mode, Risk: risk.Level, Mandatory: risk.Mandatory,
		Decision: "allowed", Status: "prepared", ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	view.Request.CWD = sealed.Binding.CWD
	view.Request.Transport = sealed.Binding.Transport
	view.ConnectionName = sealed.Binding.SSH.Name
	view.TargetAccount = sealed.Binding.SSH.Username
	view.FileDiff = executionFileDiff(sealed)
	if risk.Approval {
		view.Decision = "pending"
	}
	if risk.Denied {
		view.Decision, view.Status = "denied", "cancelled"
		view.Code = risk.Code
	}
	sealed.PolicyDenied = risk.Denied
	sealed.PolicyRisk = &risk
	if sealed.Review != nil && sealed.ReviewPurpose == "" {
		sealed.ReviewPurpose = reviewPurpose(risk)
	}
	// Bind replay semantics to the authenticated request, including late Agent receipts.
	sealed.ResultVersion = currentResultVersion
	plain, err := json.Marshal(sealed)
	if err != nil {
		return view, err
	}
	defer clear(plain)
	view.Digest = digestExecution(plain)
	ciphertext := s.vault.Seal(operationAAD(view.ID), plain)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	// Serialize admission across Panels and verify the source turn binding.
	boundMode, version, err := executionToolPolicy(ctx, tx, actor.ID, conversation, tool, true)
	if err != nil || version != sealed.PolicyVersion || boundMode != mode {
		return view, ErrExecution
	}
	if IsAssetTransfer(sealed.Action) {
		var used bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM execution_operations WHERE tool_id=$1)", tool).Scan(&used); err != nil {
			return view, err
		}
		if used {
			return view, executionFailure("copy_order_used", "这条复制请求已经受理，请查看原结果")
		}
	}
	if sealed.Action == "personal_copy_file" {
		order, turn, err := s.personalCopyOrder(ctx, tx, actor.ID, conversation, tool)
		if err != nil {
			return view, err
		}
		if sealed.Request.PersonalCopy == nil || *sealed.Request.PersonalCopy != order {
			return view, ErrExecution
		}
		// The locked conversation serializes duplicate calls, including across Panels.
		var used bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_operations o
JOIN ai_tool_calls tc ON tc.id=o.tool_id WHERE tc.turn_id=$1 AND o.action='personal_copy_file')`, turn).Scan(&used)
		if err != nil {
			return view, err
		}
		if used {
			return view, executionFailure("copy_order_used", "这条复制请求已经受理，请查看原结果")
		}
	}
	if err := checkUnresolvedResource(ctx, tx, conversation, sealed.Action, sealed.Binding.Resource, 0); err != nil {
		return view, err
	}
	if sealed.Binding.Resource.Kind == "registration" {
		if sealed.Request.Registration == nil || newSession || sealed.Binding.ID != 0 {
			return view, ErrExecution
		}
		if err := checkRegistrationCall(ctx, tx, actor.ID, conversation, tool, sealed.Action); err != nil {
			return view, err
		}
	} else if newSession {
		if err := s.insertSession(ctx, tx, actor, token, conversation, sealed.Binding); err != nil {
			return view, err
		}
	} else {
		var revision idgen.Long
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM execution_sessions
WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND conversation_id=$4 FOR UPDATE`, sealed.Binding.ID, actor.ID, secrets.Hash(token), conversation).Scan(&revision); err != nil || revision != sealed.Binding.Revision {
			return view, ErrExecution
		}
	}
	if sealed.Binding.ID != 0 && sealed.Action != "get_execution_status" && sealed.Action != "get_database_session_context" && sealed.Action != "close_execution_session" {
		var unknown bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_operations
WHERE execution_session_id=$1 AND status IN ('running','unknown'))`, sealed.Binding.ID).Scan(&unknown); err != nil || unknown {
			return view, ErrExecution
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO execution_operations
(id,user_id,session_hash,conversation_id,tool_id,execution_session_id,action,encrypted_request,request_sha256,mode,policy_version,session_revision,requires_approval,mandatory,reason,decision,status,expires_at)
VALUES($1,$2,$3,$4,NULLIF($5::bigint,0),NULLIF($6::bigint,0),$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		view.ID, actor.ID, secrets.Hash(token), conversation, tool, view.SessionID, view.Action, ciphertext, view.Digest,
		mode, version, sealed.Binding.Revision, risk.Approval, risk.Mandatory, risk.Code, view.Decision, view.Status, view.ExpiresAt)
	if err != nil {
		return view, err
	}
	if sealed.Review != nil {
		view.ReviewStatus = "unconfigured"
		if sealed.Review.ModelID > 0 && s.reviewer != nil {
			view.ReviewStatus = "reviewing"
		}
		view.Review = executionReviewView(sealed.ReviewPurpose, view.ReviewStatus, *sealed.Review, ReviewResult{}, nil)
		if view.ReviewStatus == "unconfigured" {
			view.Review.ErrorCode = "review_unconfigured"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO execution_reviews
(operation_id,model_id,model_version,settings_version,status)
VALUES($1,NULLIF($2::bigint,0),$3,$4,$5)`, view.ID, sealed.Review.ModelID,
			sealed.Review.ModelVersion, sealed.Review.SettingsVersion, view.ReviewStatus); err != nil {
			return view, err
		}
	}
	refs, err := json.Marshal([]ResourceRef{sealed.Binding.Resource})
	if err != nil {
		return view, err
	}
	if tool != 0 {
		result, err := tx.ExecContext(ctx, `UPDATE ai_tool_calls SET resource_refs=$2 WHERE id=$1
AND turn_id IN (SELECT id FROM ai_turns WHERE conversation_id=$3)`, tool, string(refs), conversation)
		if err != nil {
			return view, err
		}
		count, err := result.RowsAffected()
		if err != nil || count != 1 {
			return view, ErrExecution
		}
	}
	detail := BindExecutionAudit(auth.UserAudit(actor.ID, decisionOutcome(view.Decision), string(mode)), view.ID, tool)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.policy."+view.Decision, fmt.Sprint(view.ID), bindingAudit(detail, sealed.Binding)); err != nil {
		return view, err
	}
	return view, tx.Commit()
}

func (s *ExecutionService) await(ctx context.Context, actor *auth.User, token string, conversation, operation idgen.ID, binding executionBinding) error {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := s.resource(ctx, actor, token, binding); err != nil {
			return err
		}
		var decision, status string
		var unexpired, currentMode bool
		err := s.db.QueryRowContext(ctx, `SELECT o.decision,o.status,o.expires_at>now(),o.policy_version=COALESCE(t.execution_mode_version,c.execution_policy_version)
FROM execution_operations o JOIN ai_conversations c ON c.id=o.conversation_id
LEFT JOIN ai_tool_calls tc ON tc.id=o.tool_id LEFT JOIN ai_turns t ON t.id=tc.turn_id AND t.conversation_id=c.id
WHERE o.id=$1 AND o.user_id=$2 AND o.session_hash=$3 AND c.id=$4 AND NOT c.archived`, operation, actor.ID, secrets.Hash(token), conversation).Scan(&decision, &status, &unexpired, &currentMode)
		if err != nil {
			return err
		}
		if !unexpired {
			return &executionError{code: "approval_expired", message: "批准已过期", cause: ErrPending}
		}
		if !currentMode {
			return &executionError{code: "approval_changed", message: "执行权限模式已变化", cause: ErrPending}
		}
		if status != "prepared" {
			return ErrPending
		}
		switch decision {
		case "allowed":
			return nil
		case "pending":
		case "denied":
			return &executionError{code: "user_denied", message: "已拒绝", cause: ErrPending}
		default:
			return ErrPending
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *ExecutionService) consume(ctx context.Context, actor *auth.User, token string, conversation, operation idgen.ID, binding executionBinding, version idgen.Long, copyOrder *fileaccess.PersonalCopy) error {
	if err := s.resource(ctx, actor, token, binding); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var action string
	var requiresApproval, mandatory bool
	var tool idgen.ID
	if err := tx.QueryRowContext(ctx, "SELECT action,COALESCE(tool_id,0),requires_approval,mandatory FROM execution_operations WHERE id=$1", operation).Scan(&action, &tool, &requiresApproval, &mandatory); err != nil {
		return err
	}
	_, current, err := executionToolPolicy(ctx, tx, actor.ID, conversation, tool, true)
	if err != nil || current != version {
		return ErrExecution
	}
	if err := s.checkReview(ctx, tx, operation); err != nil {
		return executionFailure("review_configuration_changed", "审查配置已变化，请重新发起操作")
	}
	if action == "personal_copy_file" {
		order, _, err := s.personalCopyOrder(ctx, tx, actor.ID, conversation, tool)
		if err != nil {
			return err
		}
		if copyOrder == nil || order != *copyOrder {
			return executionFailure("copy_order_changed", "复制请求已变化，请重新发起")
		}
	}
	registration := binding.Resource.Kind == "registration"
	if IsAssetTransfer(action) {
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT true FROM ai_tool_calls tc JOIN ai_turns t ON t.id=tc.turn_id
 WHERE tc.id=$1 AND tc.name=$2 AND tc.status='running' AND t.source='user' AND t.status='running'
 AND t.user_id=$3 AND t.conversation_id=$4 AND NOT EXISTS (
 SELECT 1 FROM ai_user_messages m WHERE m.target_turn_id=t.id AND m.mode='steer'
 AND m.status='pending' AND m.id>COALESCE(tc.steering_through_id,0)) FOR UPDATE OF t`, tool, action, actor.ID, conversation).Scan(&live); err != nil {
			return executionFailure("copy_turn_changed", "当前对话已变化，请重新提出复制")
		}
	}
	if registration || (action == "personal_copy_file" && requiresApproval) || (IsAssetTransfer(action) && mandatory) {
		// Only a decision by the signed-in user creates this audit event.
		var confirmed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_logs WHERE actor=$1 AND created_at >= now() - interval '10 minutes' AND action='execution.approval.allowed' AND target=$2)`, actor.Username, fmt.Sprint(operation)).Scan(&confirmed); err != nil {
			return err
		}
		if !confirmed {
			if registration {
				return executionFailure("registration_confirmation_required", "此操作需要本人确认")
			}
			return executionFailure("copy_confirmation_required", "复制需要本人确认")
		}
	}
	if err := checkUnresolvedResource(ctx, tx, conversation, action, binding.Resource, operation); err != nil {
		return err
	}
	if registration {
		if err := checkRegistrationCall(ctx, tx, actor.ID, conversation, tool, action); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE execution_operations SET status='running',started_at=now()
WHERE id=$1 AND conversation_id=$2 AND user_id=$3 AND session_hash=$4 AND decision='allowed'
AND status='prepared' AND expires_at>now() AND policy_version=$5 AND session_revision=$6
AND (($8 AND execution_session_id IS NULL AND $7::bigint=0) OR
     (NOT $8 AND execution_session_id=$7 AND EXISTS(SELECT 1 FROM execution_sessions WHERE id=$7 AND revision=$6 AND state IN ('opening','active','lost'))))`,
		operation, conversation, actor.ID, secrets.Hash(token), version, binding.Revision, binding.ID, registration)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return ErrExecution
	}
	detail := BindExecutionAudit(auth.UserAudit(actor.ID, "dispatched", ""), operation, tool)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.dispatched", fmt.Sprint(operation), bindingAudit(detail, binding)); err != nil {
		return err
	}
	return tx.Commit()
}

// The conversation row is locked by both callers. A second session or a
// prepared request cannot replay an unresolved change against the same resource.
func checkUnresolvedResource(ctx context.Context, tx *sql.Tx, conversation idgen.ID, action string, resource ResourceRef, exclude idgen.ID) error {
	if workspaceRead(action) || action == "get_execution_status" || action == "get_database_session_context" || action == "close_execution_session" {
		return nil
	}
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_operations o
JOIN execution_sessions s ON s.id=o.execution_session_id
WHERE o.conversation_id=$1 AND o.id<>$2 AND o.status IN ('running','unknown')
AND o.action NOT IN ('get_execution_status','get_database_session_context','close_execution_session')
AND s.resource_kind=$3 AND s.resource_id=$4
AND ($3<>'workspace' OR o.status='running'))`, conversation, exclude, resource.Kind, resource.ID).Scan(&blocked)
	if err != nil {
		return err
	}
	if blocked {
		return executionFailure("execution_previous_unresolved", "请先查询该资源的上一个任务，或取消仍在运行的任务")
	}
	return nil
}

func (s *ExecutionService) cancelPrepared(operation idgen.ID) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A cancellation cannot rewrite an already dispatched operation as unexecuted.
	_, _ = s.db.ExecContext(ctx, `WITH cancelled AS (
UPDATE execution_operations SET decision=CASE WHEN decision='pending' AND expires_at<=now() THEN 'expired' WHEN decision='denied' THEN 'denied' ELSE 'cancelled' END,status='cancelled',finished_at=now()
WHERE id=$1 AND status='prepared' RETURNING id)
UPDATE execution_reviews SET status='failed',finished_at=now()
WHERE operation_id IN (SELECT id FROM cancelled) AND status='reviewing'`, operation)
}

func (s *ExecutionService) saveSession(ctx context.Context, item *managedExecution) error {
	plain, err := json.Marshal(item.binding)
	if err != nil {
		return err
	}
	defer clear(plain)
	_, err = s.db.ExecContext(ctx, `UPDATE execution_sessions SET encrypted_binding=$2,state=$3,revision=$4,updated_at=now() WHERE id=$1`,
		item.binding.ID, s.vault.Seal("execution-session:"+fmt.Sprint(item.binding.ID), plain), item.binding.State, item.binding.Revision)
	return err
}

// The outcome describes the decision itself, before any command runs.
func decisionOutcome(decision string) string {
	switch decision {
	case "allowed", "approved":
		return "succeeded"
	case "denied", "failed":
		return decision
	case "ask", "pending":
		return "requested"
	default:
		return "unknown"
	}
}

func (s *ExecutionService) finish(actor *auth.User, operation idgen.ID, status string, result []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tool idgen.ID
	err = tx.QueryRowContext(ctx, `UPDATE execution_operations SET status=$2,encrypted_result=$3,finished_at=now()
WHERE id=$1 AND status='running' RETURNING COALESCE(tool_id,0)`, operation, status, s.vault.Seal("execution-result:"+fmt.Sprint(operation), result)).Scan(&tool)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrExecution
	}
	if err != nil {
		return err
	}
	detail := BindExecutionAudit(auth.CompletionAudit(actor.ID, status, ""), operation, tool)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution."+status, fmt.Sprint(operation), detail); err != nil {
		return err
	}
	return tx.Commit()
}
