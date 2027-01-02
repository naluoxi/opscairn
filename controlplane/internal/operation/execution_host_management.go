package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

type hostManagementPlan struct {
	File         *execution.FileSnapshot `json:"file,omitempty"`
	After        *string                 `json:"after,omitempty"`
	Replacements int                     `json:"replacements,omitempty"`
}

func hostManagementAction(action string) bool {
	switch action {
	case "read_file", "edit_file":
		return true
	}
	return false
}

func (s *ExecutionService) executeHostManagement(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, action string, raw json.RawMessage, emit func(ApprovalView) error) (ExecutionOutcome, error) {
	var outcome ExecutionOutcome
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	mode, version, err := s.toolMode(ctx, actor, token, conversation, tool)
	if err != nil {
		return outcome, err
	}
	var toolVersion int
	if err := s.db.QueryRowContext(ctx, "SELECT tool_version FROM ai_conversations WHERE id=$1 AND user_id=$2 AND NOT archived", conversation, actor.ID).Scan(&toolVersion); err != nil || toolVersion < 6 || (toolVersion > 9 && !SupportsPersonalCopy(toolVersion)) {
		return outcome, executionFailure("unsupported_execution_action", "请在新对话中使用此工具")
	}
	request, err := decodeHostManagementRequest(raw, toolVersion, action)
	if err != nil {
		return outcome, err
	}
	target, first, err := firstSessionTarget(toolVersion, action, raw, request)
	if err != nil {
		return outcome, err
	}
	if executionHasFields(raw, "background", "wait") || !first && (request.SessionID <= 0 || request.Transport != "" || request.HostID != 0 || request.ConnectionID != 0 || request.DatabaseID != 0 || request.CWD != "") || request.ExecutionID != 0 || request.Command != "" || request.SQL != "" || request.InputRef != 0 || request.InputPurpose != "" || request.PrivateOutput || request.CredentialRef != 0 || strings.TrimSpace(request.Description) == "" || strings.TrimSpace(request.Reason) == "" {
		return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	var item *managedExecution
	if first {
		item, err = s.reserveSession(ctx, actor, token, conversation, target)
	} else {
		item, err = s.lockSession(ctx, actor, token, conversation, request.SessionID)
	}
	if err != nil {
		return outcome, err
	}
	defer item.op.Unlock()
	dispatched := false
	if first {
		defer func() {
			if !dispatched {
				s.discardFirstSession(item)
			}
		}()
		request.SessionID = item.binding.ID
	}
	if item.binding.Transport != "agent" || !first && item.binding.State != "active" || item.job != nil && item.job.isActive() {
		return outcome, executionFailure("execution_unsupported", "此工具需要空闲的原 Agent 会话")
	}
	if err := s.resource(ctx, actor, token, item.binding); err != nil {
		return outcome, err
	}
	instance, err := s.hub.ManagementExecutionInstance(item.binding.AgentID)
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		return outcome, err
	}
	if err != nil || instance != item.binding.Instance {
		return outcome, executionFailure("execution_unsupported", "请更新 Agent 并新建执行会话")
	}
	plan, risk, err := s.prepareHostManagement(ctx, actor, token, conversation, item, action, &request, toolVersion, mode)
	if err != nil {
		return outcome, err
	}
	if first {
		if err := s.openFirstSession(ctx, actor, token, conversation, tool, item, action, mode, version); err != nil {
			return outcome, err
		}
	}
	sealed := sealedExecution{Action: action, Request: request, Binding: item.binding, PolicyVersion: version, HostManagement: plan, PolicyRisk: &risk, ReviewPurpose: reviewPurpose(risk), Review: s.reviewConfiguration(ctx, mode, risk)}
	view, err := s.prepare(ctx, actor, token, conversation, tool, sealed, mode, risk, false)
	if err != nil {
		return outcome, err
	}
	view.FileDiff = executionFileDiff(sealed)
	emitView := func() error {
		if emit != nil {
			return emit(view)
		}
		return nil
	}
	if err := emitView(); err != nil {
		s.cancelPrepared(view.ID)
		return outcome, err
	}
	go s.watch(ctx, cancel, actor, token, item.binding)
	if sealed.Review != nil && view.ReviewStatus == "reviewing" {
		if err := s.review(ctx, actor, token, conversation, tool, &view, sealed); err != nil {
			s.cancelPrepared(view.ID)
			return outcome, err
		}
		if err := emitView(); err != nil {
			s.cancelPrepared(view.ID)
			return outcome, err
		}
	}
	if risk.Approval {
		if err := s.await(ctx, actor, token, conversation, view.ID, item.binding); err != nil {
			s.cancelPrepared(view.ID)
			return outcome, err
		}
	}
	if err := s.consume(ctx, actor, token, conversation, view.ID, item.binding, version, nil); err != nil {
		s.cancelPrepared(view.ID)
		return outcome, err
	}
	dispatched = true
	return s.runHostManagement(ctx, actor, token, item, view.ID, sealed, first)
}

func (s *ExecutionService) runHostManagement(ctx context.Context, actor *auth.User, token string, item *managedExecution, operationID idgen.ID, sealed sealedExecution, first bool) (ExecutionOutcome, error) {
	var outcome ExecutionOutcome
	data, unknown, dispatchErr := s.dispatchHostManagement(ctx, actor, token, item, operationID, sealed)
	if first && data != nil {
		data["session"] = item.binding.ExecutionSessionView
	}
	item.touched = time.Now()
	item.binding.Revision++
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := s.saveSession(saveCtx, item); err != nil {
		unknown = true
	}
	saveCancel()
	status := "completed"
	if dispatchErr != nil {
		status = "failed"
	}
	if unknown {
		status = "unknown"
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return outcome, err
	}
	defer clear(encoded)
	if err := s.finish(actor, operationID, status, encoded); err != nil {
		if item.direct != nil {
			return directUnknown(operationID, item.binding), nil
		}
		return outcome, ErrOutcomeUnknown
	}
	outcome.Data = currentResultVersion.project(encoded, false)
	outcome.Refs = []ResourceRef{item.binding.Resource}
	outcome.Failed, outcome.Stop = dispatchErr != nil || unknown, unknown
	return outcome, nil
}

func (s *ExecutionService) managementSnapshot(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID, item *managedExecution, allowEdit bool) (sealedExecution, map[string]json.RawMessage, error) {
	var sealed sealedExecution
	var request, result []byte
	if id <= 0 || (item.direct == nil && s.identity(ctx, actor, token) != nil) {
		return sealed, nil, ErrExecution
	}
	owner := executionOwner{actor: actor, token: token, conversation: conversation, direct: item.direct}
	err := s.db.QueryRowContext(ctx, `SELECT encrypted_request,encrypted_result FROM execution_operations
WHERE id=$1 AND user_id=$2 AND (conversation_id IS NOT NULL OR session_hash=$3) AND conversation_id IS NOT DISTINCT FROM $4 AND (action='read_file' OR ($5 AND action='edit_file')) AND status='completed'`, id, actor.ID, owner.login(), owner.conversationID(), allowEdit).Scan(&request, &result)
	if err != nil {
		return sealed, nil, authz.ErrNotFound
	}
	plain, err := s.vault.Open(operationAAD(id), request)
	if err != nil {
		return sealed, nil, err
	}
	defer clear(plain)
	if err := json.Unmarshal(plain, &sealed); err != nil {
		return sealed, nil, err
	}
	if sealed.Action != "read_file" && (!allowEdit || sealed.Action != "edit_file" || sealed.HostManagement == nil || sealed.HostManagement.After == nil) {
		return sealed, nil, ErrExecution
	}
	b := sealed.Binding
	if b.ID != item.binding.ID || b.AgentID != item.binding.AgentID || b.Instance != item.binding.Instance || b.RemoteID != item.binding.RemoteID || b.Resource != item.binding.Resource {
		return sealed, nil, ErrExecution
	}
	plainResult, err := s.vault.Open("execution-result:"+fmt.Sprint(id), result)
	if err != nil {
		return sealed, nil, err
	}
	defer clear(plainResult)
	var data map[string]json.RawMessage
	err = json.Unmarshal(plainResult, &data)
	return sealed, data, err
}

// A transport failure is never permission to resend the original mutation.
// This endpoint can only ask the same Agent process for its retained receipt.
func (s *ExecutionService) hostManagementOutput(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) (ExecutionOutcome, bool, error) {
	return s.hostManagementOutputFor(ctx, panelOwner(actor, token, conversation), id)
}

func (s *ExecutionService) hostManagementOutputFor(ctx context.Context, owner executionOwner, id idgen.ID) (outcome ExecutionOutcome, handled bool, outputErr error) {
	actor := owner.actor
	if id <= 0 {
		return outcome, false, nil
	}
	var action, status string
	var encryptedRequest, encryptedResult []byte
	err := s.db.QueryRowContext(ctx, `SELECT action,status,encrypted_request,encrypted_result FROM execution_operations
WHERE id=$1 AND user_id=$2 AND (conversation_id IS NOT NULL OR session_hash=$3) AND conversation_id IS NOT DISTINCT FROM $4`, id, actor.ID, owner.login(), owner.conversationID()).Scan(&action, &status, &encryptedRequest, &encryptedResult)
	if err != nil || !hostManagementAction(action) {
		return outcome, false, nil
	}
	plain, err := s.vault.Open(operationAAD(id), encryptedRequest)
	if err != nil {
		return outcome, true, err
	}
	defer clear(plain)
	var sealed sealedExecution
	if json.Unmarshal(plain, &sealed) != nil {
		return outcome, true, ErrExecution
	}
	owner = owner.withScope(directScope(action))
	if err := s.checkOwner(ctx, owner, sealed.Binding); err != nil {
		return outcome, true, err
	}
	if owner.direct != nil {
		defer func() {
			if outputErr == nil {
				if err := s.checkOwner(ctx, owner, sealed.Binding); err != nil {
					outcome, outputErr = ExecutionOutcome{}, err
				}
			}
		}()
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "execution.output.read", fmt.Sprint(id), callAudit(ctx, actor.ID, "requested", "")); err != nil {
		return outcome, true, err
	}
	var result []byte
	if len(encryptedResult) != 0 {
		result, err = s.vault.Open("execution-result:"+fmt.Sprint(id), encryptedResult)
		if err != nil {
			return outcome, true, err
		}
	} else if status == "unknown" || status == "running" {
		result, _ = json.Marshal(managementPendingData(id, nil))
	} else {
		return outcome, true, ErrExecution
	}
	defer clear(result)
	if status == "unknown" || status == "running" {
		response, err := s.hub.ExchangeExecution(ctx, sealed.Binding.AgentID, execution.Request{Action: "manage_result", Instance: sealed.Binding.Instance, Session: sealed.Binding.RemoteID, Management: &execution.ManagementRequest{ID: fmt.Sprint(id)}})
		if err != nil || response.Management == nil || !response.Management.OutcomeKnown {
			outcome.Data = sealed.ResultVersion.project(result, false)
			outcome.Refs = []ResourceRef{sealed.Binding.Resource}
			outcome.Failed, outcome.Stop = true, true
			return outcome, true, nil
		}
		encoded, nextStatus, err := s.retainedManagementResult(actor, id, sealed, response.Management, result)
		if err != nil {
			return outcome, true, err
		}
		defer clear(encoded)
		status = nextStatus
		outcome.Data = sealed.ResultVersion.project(encoded, false)
	} else {
		outcome.Data = sealed.ResultVersion.project(result, false)
	}
	outcome.Refs = []ResourceRef{sealed.Binding.Resource}
	outcome.Failed = status != "completed"
	outcome.Stop = status == "unknown"
	return outcome, true, nil
}

func (s *ExecutionService) retainedManagementResult(actor *auth.User, id idgen.ID, sealed sealedExecution, response *execution.ManagementResponse, pending []byte) ([]byte, string, error) {
	data, resultErr := s.managementResult(sealed, id, response, pending)
	if resultErr != nil && data == nil {
		return nil, "", resultErr
	}
	status := "completed"
	if resultErr != nil || response.ErrorCode != "" {
		status = "failed"
	}
	if errors.Is(resultErr, ErrOutcomeUnknown) || !response.OutcomeKnown {
		status = "unknown"
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, "", err
	}
	if err := s.reconcileHostManagement(actor, id, status, encoded); err != nil {
		clear(encoded)
		return nil, "", err
	}
	return encoded, status, nil
}

func (s *ExecutionService) reconcileHostManagement(actor *auth.User, id idgen.ID, status string, result []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tool idgen.ID
	err = tx.QueryRowContext(ctx, `UPDATE execution_operations SET status=$2,encrypted_result=$3,finished_at=now()
WHERE id=$1 AND status IN ('running','unknown') AND action IN ('read_file','edit_file') RETURNING COALESCE(tool_id,0)`, id, status, s.vault.Seal("execution-result:"+fmt.Sprint(id), result)).Scan(&tool)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrExecution
	}
	if err != nil {
		return err
	}
	detail := BindExecutionAudit(auth.CompletionAudit(actor.ID, status, "retained_management_result"), id, tool)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution."+status, fmt.Sprint(id), detail); err != nil {
		return err
	}
	return tx.Commit()
}
