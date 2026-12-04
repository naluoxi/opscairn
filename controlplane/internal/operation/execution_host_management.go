package operation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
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
	if !first && (request.SessionID <= 0 || request.Transport != "" || request.HostID != 0 || request.ConnectionID != 0 || request.DatabaseID != 0 || request.CWD != "") || request.ExecutionID != 0 || request.Command != "" || request.SQL != "" || request.PrivateOutput || request.CredentialRef != 0 || strings.TrimSpace(request.Description) == "" || strings.TrimSpace(request.Reason) == "" {
		return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	if executionContainsSecret(request) {
		return outcome, executionFailure("secret_channel_required", "此操作包含凭据，需要受控秘密通道")
	}
	var item *managedExecution
	if first {
		item, err = s.reserveSession(ctx, actor, token, conversation, target)
	} else {
		item, err = s.session(actor, token, conversation, request.SessionID)
	}
	if err != nil {
		return outcome, err
	}
	if !first && !item.op.TryLock() {
		return outcome, executionFailure("execution_busy", "执行会话正忙")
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
	data, unknown, dispatchErr := s.dispatchHostManagement(ctx, actor, token, item, view.ID, sealed)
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
	if err := s.finish(actor, view.ID, status, encoded); err != nil {
		return outcome, ErrOutcomeUnknown
	}
	outcome.Data = publicHostManagementResult(encoded)
	outcome.Refs = []ResourceRef{item.binding.Resource}
	outcome.Failed, outcome.Stop = dispatchErr != nil || unknown, unknown
	return outcome, nil
}

func (s *ExecutionService) managementSnapshot(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID, item *managedExecution, allowEdit bool) (sealedExecution, map[string]json.RawMessage, error) {
	var sealed sealedExecution
	var request, result []byte
	if id <= 0 {
		return sealed, nil, ErrExecution
	}
	err := s.db.QueryRowContext(ctx, `SELECT encrypted_request,encrypted_result FROM execution_operations
WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND conversation_id=$4 AND (action='read_file' OR ($5 AND action='edit_file')) AND status='completed'`, id, actor.ID, secrets.Hash(token), conversation, allowEdit).Scan(&request, &result)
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

func publicHostManagementResult(encoded []byte) json.RawMessage {
	var data map[string]json.RawMessage
	if json.Unmarshal(encoded, &data) != nil {
		return json.RawMessage(`{"error":"执行结果无法安全解析"}`)
	}
	delete(data, "private_credential")
	delete(data, "file_snapshot")
	public, _ := json.Marshal(data)
	redacted, _ := redactExecutionData(public)
	return redacted
}

// A transport failure is never permission to resend the original mutation.
// This endpoint can only ask the same Agent process for its retained receipt.
func (s *ExecutionService) hostManagementOutput(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) (ExecutionOutcome, bool, error) {
	var outcome ExecutionOutcome
	if id <= 0 {
		return outcome, false, nil
	}
	var action, status string
	var encryptedRequest, encryptedResult []byte
	err := s.db.QueryRowContext(ctx, `SELECT action,status,encrypted_request,encrypted_result FROM execution_operations
WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND conversation_id=$4`, id, actor.ID, secrets.Hash(token), conversation).Scan(&action, &status, &encryptedRequest, &encryptedResult)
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
	if err := s.resource(ctx, actor, token, sealed.Binding); err != nil {
		return outcome, true, err
	}
	if err := s.audit.Audit(ctx, actor.Username, "execution.output.read", fmt.Sprint(id), ""); err != nil {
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
			outcome.Data = publicHostManagementResult(result)
			outcome.Failed, outcome.Stop = true, true
			return outcome, true, nil
		}
		encoded, nextStatus, err := s.retainedManagementResult(actor, id, sealed, response.Management, result)
		if err != nil {
			return outcome, true, err
		}
		defer clear(encoded)
		status = nextStatus
		outcome.Data = publicHostManagementResult(encoded)
	} else {
		outcome.Data = publicHostManagementResult(result)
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
	changed, err := tx.ExecContext(ctx, `UPDATE execution_operations SET status=$2,encrypted_result=$3,finished_at=now()
WHERE id=$1 AND status IN ('running','unknown') AND action IN ('read_file','edit_file')`, id, status, s.vault.Seal("execution-result:"+fmt.Sprint(id), result))
	if err != nil {
		return err
	}
	count, err := changed.RowsAffected()
	if err != nil || count != 1 {
		return ErrExecution
	}
	if err := s.audit.AuditInTx(ctx, tx, actor.Username, "execution."+status, fmt.Sprint(id), "retained_management_result"); err != nil {
		return err
	}
	return tx.Commit()
}
