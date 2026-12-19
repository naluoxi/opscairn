package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

type FileUndoView struct {
	ID                idgen.ID           `json:"id"`
	SourceOperationID idgen.ID           `json:"source_operation_id"`
	RequestID         string             `json:"request_id"`
	Status            string             `json:"status"`
	Code              string             `json:"code,omitempty"`
	FileDiff          *ExecutionFileDiff `json:"file_diff,omitempty"`
}

type fileUndoIntent struct {
	SourceOperationID idgen.ID `json:"source_operation_id"`
	RequestID         string   `json:"request_id"`
}

// loadFileUndoSource binds the footer's complete, continuous per-turn change
// to its last confirmed actual version. It never falls back to the last Edit.
func (s *ExecutionService) loadFileUndoSource(ctx context.Context, actor *auth.User, conversation, source idgen.ID) (sealedExecution, string, error) {
	var sealed sealedExecution
	if s == nil || actor == nil || actor.ID <= 0 {
		return sealed, "", authz.ErrDenied
	}
	var turn, asset idgen.ID
	var request, result []byte
	err := s.db.QueryRowContext(ctx, `SELECT tc.turn_id,e.resource_id,o.encrypted_request,o.encrypted_result
FROM execution_operations o JOIN ai_tool_calls tc ON tc.id=o.tool_id
JOIN execution_sessions e ON e.id=o.execution_session_id AND e.user_id=o.user_id AND e.conversation_id=o.conversation_id AND e.resource_kind='host'
WHERE o.id=$1 AND o.user_id=$2 AND o.conversation_id=$3 AND o.action='edit_file'
AND o.status='completed' AND o.decision='allowed' AND o.finished_at IS NOT NULL AND o.undo_of_operation_id IS NULL`, source, actor.ID, conversation).Scan(&turn, &asset, &request, &result)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sealed, "", authz.ErrNotFound
		}
		return sealed, "", err
	}
	if allowed, err := s.access.CanAccessHost(ctx, actor, asset); err != nil {
		return sealed, "", err
	} else if !allowed {
		return sealed, "", authz.ErrDenied
	}
	changes, err := s.FileChanges(ctx, actor, conversation, turn)
	if err != nil {
		return sealed, "", err
	}
	var change *ExecutionFileChange
	for i := range changes {
		if changes[i].OperationID == source && changes[i].NetKnown && changes[i].Before != changes[i].After {
			change = &changes[i]
			break
		}
	}
	if change == nil {
		return sealed, "", executionFailure("file_undo_unavailable", "此文件修改没有可安全撤销的完整版本链")
	}
	plain, err := s.vault.Open(operationAAD(source), request)
	if err != nil {
		return sealed, "", err
	}
	err = json.Unmarshal(plain, &sealed)
	clear(plain)
	if err != nil || sealed.HostManagement == nil || sealed.HostManagement.After == nil || sealed.HostManagement.File == nil {
		return sealed, "", ErrExecution
	}
	plain, err = s.vault.Open("execution-result:"+fmt.Sprint(source), result)
	if err != nil {
		return sealed, "", err
	}
	var receipt struct {
		ExecutionID  idgen.ID                `json:"execution_id"`
		Status       string                  `json:"status"`
		OutcomeKnown bool                    `json:"outcome_known"`
		Changed      bool                    `json:"changed"`
		FileSnapshot *execution.FileSnapshot `json:"file_snapshot"`
	}
	err = json.Unmarshal(plain, &receipt)
	clear(plain)
	if err != nil || receipt.ExecutionID != source || receipt.Status != "completed" || !receipt.OutcomeKnown || !receipt.Changed || !confirmedFileEditSnapshot(sealed, receipt.FileSnapshot) || receipt.FileSnapshot.Content != change.After {
		return sealed, "", executionFailure("file_undo_unavailable", "此文件修改缺少已确认的实际版本")
	}
	sealed.HostManagement.File = receipt.FileSnapshot
	if err := s.checkFileUndoChain(ctx, actor, conversation, turn, source, sealed, change.Before); err != nil {
		return sealed, "", err
	}
	return sealed, change.Before, nil
}

// The historical projection deliberately skips unconfirmed receipts. An undo
// must additionally reject an incomplete chain, including a missing first
// receipt; otherwise C→A could silently become C→B.
func (s *ExecutionService) checkFileUndoChain(ctx context.Context, actor *auth.User, conversation, turn, source idgen.ID, target sealedExecution, restore string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.encrypted_request,o.encrypted_result
FROM execution_operations o JOIN ai_tool_calls tc ON tc.id=o.tool_id
WHERE tc.turn_id=$1 AND o.user_id=$2 AND o.conversation_id=$3 AND o.action='edit_file'
AND o.status='completed' AND o.decision='allowed' AND o.finished_at IS NOT NULL ORDER BY o.finished_at,o.id`, turn, actor.ID, conversation)
	if err != nil {
		return err
	}
	defer rows.Close()
	var last *execution.FileSnapshot
	var latestChange idgen.ID
	first := true
	for rows.Next() {
		var id idgen.ID
		var request, result []byte
		if err := rows.Scan(&id, &request, &result); err != nil {
			return err
		}
		plain, err := s.vault.Open(operationAAD(id), request)
		if err != nil {
			return err
		}
		var sealed sealedExecution
		err = json.Unmarshal(plain, &sealed)
		clear(plain)
		if err != nil || sealed.HostManagement == nil || sealed.HostManagement.File == nil {
			return ErrExecution
		}
		before := sealed.HostManagement.File
		if sealed.Binding.Resource != target.Binding.Resource || sealed.Binding.AgentID != target.Binding.AgentID || sealed.Binding.Instance != target.Binding.Instance || before.Path != target.HostManagement.File.Path {
			continue
		}
		if sealed.HostManagement.After == nil || first && before.Content != restore || last != nil && *last != *before {
			return executionFailure("file_undo_unavailable", "此文件修改没有可安全撤销的完整版本链")
		}
		plain, err = s.vault.Open("execution-result:"+fmt.Sprint(id), result)
		if err != nil {
			return err
		}
		var receipt struct {
			ExecutionID  idgen.ID                `json:"execution_id"`
			Status       string                  `json:"status"`
			OutcomeKnown bool                    `json:"outcome_known"`
			Changed      bool                    `json:"changed"`
			FileSnapshot *execution.FileSnapshot `json:"file_snapshot"`
		}
		err = json.Unmarshal(plain, &receipt)
		clear(plain)
		changed := before.Content != *sealed.HostManagement.After
		if err != nil || receipt.ExecutionID != id || receipt.Status != "completed" || !receipt.OutcomeKnown || receipt.Changed != changed || !confirmedFileEditSnapshot(sealed, receipt.FileSnapshot) {
			return executionFailure("file_undo_unavailable", "此文件修改缺少已确认的实际版本")
		}
		first, last = false, receipt.FileSnapshot
		if changed {
			latestChange = id
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if latestChange != source || last == nil || *last != *target.HostManagement.File {
		return executionFailure("file_undo_unavailable", "此文件修改没有可安全撤销的完整版本链")
	}
	return nil
}

// StartFileUndo records the user's manual instruction before any remote work.
// Repeating a request only reads its original record, including unknown results.
func (s *ExecutionService) StartFileUndo(ctx context.Context, actor *auth.User, token string, conversation, source idgen.ID, requestID string) (FileUndoView, error) {
	var empty FileUndoView
	request, err := uuid.Parse(requestID)
	if err != nil || request == uuid.Nil || source <= 0 {
		return empty, executionFailure("file_undo_invalid_request", "撤销请求无效")
	}
	requestID = request.String()
	mode, version, err := s.fileUndoIdentity(ctx, actor, token, conversation)
	if err != nil {
		return empty, err
	}
	if previous, err := s.fileUndoRequest(ctx, actor, token, conversation, requestID, false); err == nil {
		if previous.SourceOperationID != source {
			return empty, executionFailure("file_undo_request_conflict", "此请求已用于另一项撤销")
		}
		return previous, nil
	} else if !errors.Is(err, authz.ErrNotFound) {
		return empty, err
	}
	original, restore, err := s.loadFileUndoSource(ctx, actor, conversation, source)
	if err != nil {
		return empty, err
	}
	if s.hub == nil {
		return empty, executionFailure("agent_offline", "Agent 不在线")
	}
	item, err := s.reserveSession(ctx, actor, token, conversation, ExecutionRequest{Transport: "agent", HostID: original.Binding.Resource.ID, CWD: path.Dir(original.HostManagement.File.Path)})
	if err != nil {
		return empty, err
	}
	defer item.op.Unlock()
	if item.binding.State != "opening" {
		s.removeSession(item)
		return empty, executionFailure("file_undo_session_unavailable", "无法创建撤销会话")
	}
	reserved := false
	defer func() {
		if !reserved {
			s.removeSession(item)
		}
	}()
	instance, err := s.hub.ManagementExecutionInstance(item.binding.AgentID)
	if err != nil {
		return empty, err
	}
	if item.binding.AgentID != original.Binding.AgentID || instance != item.binding.Instance {
		return empty, executionFailure("file_undo_agent_changed", "文件所属 Agent 已变化")
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return empty, executionFailure("file_undo_interrupted", "服务正在停止，请稍后再试")
	}
	item.fileUndoActive = true
	s.workers.Add(1)
	s.mu.Unlock()
	defer func() {
		if !reserved {
			s.workers.Done()
		}
	}()
	sealed := sealedExecution{
		Action: "edit_file", Binding: item.binding, PolicyVersion: version,
		Request:        ExecutionRequest{SessionID: item.binding.ID, Path: original.HostManagement.File.Path},
		HostManagement: &hostManagementPlan{File: original.HostManagement.File, After: &restore},
		FileUndo:       &fileUndoIntent{SourceOperationID: source, RequestID: requestID},
	}
	view, err := s.admitFileUndo(ctx, actor, token, conversation, mode, sealed)
	if err != nil {
		// A concurrent identical click may have won the unique reservation.
		if previous, lookupErr := s.fileUndoRequest(ctx, actor, token, conversation, requestID, false); lookupErr == nil {
			if previous.SourceOperationID != source {
				return empty, executionFailure("file_undo_request_conflict", "此请求已用于另一项撤销")
			}
			return previous, nil
		}
		return empty, err
	}
	reserved = true
	go func() {
		defer s.workers.Done()
		defer func() {
			s.mu.Lock()
			item.fileUndoActive = false
			s.mu.Unlock()
		}()
		s.runFileUndo(actor, token, conversation, item, view.ID, sealed)
	}()
	return view, nil
}

func (s *ExecutionService) admitFileUndo(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, mode Mode, sealed sealedExecution) (FileUndoView, error) {
	view := FileUndoView{ID: s.ids.NewID(), SourceOperationID: sealed.FileUndo.SourceOperationID, RequestID: sealed.FileUndo.RequestID, Status: "prepared", FileDiff: executionFileDiff(sealed)}
	plain, err := json.Marshal(sealed)
	if err != nil {
		return view, err
	}
	defer clear(plain)
	binding, err := json.Marshal(sealed.Binding)
	if err != nil {
		return view, err
	}
	defer clear(binding)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	var owner idgen.ID
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM ai_conversations WHERE id=$1 AND user_id=$2 FOR UPDATE`, conversation, actor.ID).Scan(&owner); err != nil {
		return view, authz.ErrNotFound
	}
	var blocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_operations WHERE undo_of_operation_id=$1 AND status IN ('prepared','running','unknown','completed'))`, view.SourceOperationID).Scan(&blocked); err != nil {
		return view, err
	}
	if blocked {
		return view, executionFailure("file_undo_already_started", "此文件修改已有撤销记录")
	}
	if err := checkUnresolvedResource(ctx, tx, conversation, sealed.Action, sealed.Binding.Resource, 0); err != nil {
		return view, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO execution_sessions
(id,user_id,session_hash,conversation_id,transport,resource_kind,resource_id,encrypted_binding,state,revision)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, sealed.Binding.ID, actor.ID, secrets.Hash(token), conversation,
		sealed.Binding.Transport, sealed.Binding.Resource.Kind, sealed.Binding.Resource.ID,
		s.vault.Seal("execution-session:"+fmt.Sprint(sealed.Binding.ID), binding), sealed.Binding.State, sealed.Binding.Revision)
	if err != nil {
		return view, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO execution_operations
(id,user_id,session_hash,conversation_id,execution_session_id,action,encrypted_request,request_sha256,mode,policy_version,session_revision,requires_approval,mandatory,reason,decision,status,expires_at,undo_of_operation_id,undo_request_id)
VALUES($1,$2,$3,$4,$5,'edit_file',$6,$7,$8,$9,$10,false,false,'manual_file_undo','allowed','prepared',now()+interval '5 minutes',$11,$12)`,
		view.ID, actor.ID, secrets.Hash(token), conversation, sealed.Binding.ID, s.vault.Seal(operationAAD(view.ID), plain), secrets.Hash(string(plain)), mode, sealed.PolicyVersion, sealed.Binding.Revision, view.SourceOperationID, view.RequestID)
	if err != nil {
		return view, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.file_undo.requested", fmt.Sprint(view.ID), auth.UserAudit(actor.ID, "requested", "source="+fmt.Sprint(view.SourceOperationID))); err != nil {
		return view, err
	}
	return view, tx.Commit()
}

func (s *ExecutionService) runFileUndo(actor *auth.User, token string, conversation idgen.ID, item *managedExecution, id idgen.ID, sealed sealedExecution) {
	item.op.Lock()
	defer item.op.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	defer cancel()
	go s.watch(ctx, cancel, actor, token, item.binding)
	unknown := false
	defer func() {
		if !unknown {
			s.retire(item, "manual_file_undo")
		}
	}()
	if err := s.resource(ctx, actor, token, item.binding); err != nil {
		s.failPreparedFileUndo(actor, id, "access_denied")
		return
	}
	_, _, err := s.dispatch(ctx, actor, token, item, "open_execution_session", ExecutionRequest{}, nil, RequestApproval, 0)
	if err != nil || item.binding.State != "active" {
		s.failPreparedFileUndo(actor, id, "file_undo_session_unavailable")
		return
	}
	// A separate read ID cannot occupy the edit's retained Agent receipt ID.
	readID := fmt.Sprint(s.ids.NewID())
	response, err := s.hub.ExchangeExecution(ctx, item.binding.AgentID, execution.Request{Action: "manage", Instance: item.binding.Instance, Session: item.binding.RemoteID,
		Management: &execution.ManagementRequest{ID: readID, Kind: "file_read", File: &execution.FileRequest{Path: sealed.Request.Path}}})
	if err != nil || response.Management == nil || response.Management.ID != readID || !response.Management.OutcomeKnown || response.Management.ErrorCode != "" || response.Management.Status != "completed" || response.Management.File == nil {
		s.failPreparedFileUndo(actor, id, "file_undo_read_failed")
		return
	}
	if *response.Management.File != *sealed.HostManagement.File {
		s.failPreparedFileUndo(actor, id, "file_undo_file_changed")
		return
	}
	if err := s.consumeFileUndo(ctx, actor, token, conversation, item, id); err != nil {
		s.failPreparedFileUndo(actor, id, ExecutionErrorCode(err))
		return
	}
	data, pending, dispatchErr := s.dispatchHostManagement(ctx, actor, token, item, id, sealed)
	status := "completed"
	if pending {
		status, unknown = "unknown", true
	} else if dispatchErr != nil {
		status = "failed"
	}
	if data == nil {
		data = map[string]any{"execution_id": id, "status": status, "outcome_known": !unknown}
	}
	if dispatchErr != nil && data["code"] == nil {
		data["code"] = ExecutionErrorCode(dispatchErr)
	}
	encoded, _ := json.Marshal(data)
	defer clear(encoded)
	if err := s.finish(actor, id, status, encoded); err != nil {
		// An unrecorded receipt must remain recoverable; never resend the edit.
		unknown = true
	}
}

func (s *ExecutionService) consumeFileUndo(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, item *managedExecution, id idgen.ID) error {
	if err := s.resource(ctx, actor, token, item.binding); err != nil {
		return err
	}
	var agent string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NULL ORDER BY created_at DESC LIMIT 1`, item.binding.Resource.ID).Scan(&agent); err != nil || agent != item.binding.AgentID {
		return executionFailure("file_undo_agent_changed", "文件所属 Agent 已变化")
	}
	instance, err := s.hub.ManagementExecutionInstance(agent)
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		return err
	}
	if err != nil || instance != item.binding.Instance {
		return executionFailure("file_undo_agent_changed", "文件所属 Agent 已变化")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owner idgen.ID
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM ai_conversations WHERE id=$1 AND user_id=$2 FOR UPDATE`, conversation, actor.ID).Scan(&owner); err != nil {
		return authz.ErrNotFound
	}
	if err := checkUnresolvedResource(ctx, tx, conversation, "edit_file", item.binding.Resource, id); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE execution_operations SET status='running',started_at=now()
WHERE id=$1 AND user_id=$2 AND conversation_id=$3 AND session_hash=$4 AND undo_of_operation_id IS NOT NULL
AND decision='allowed' AND status='prepared' AND EXISTS(SELECT 1 FROM execution_sessions e
WHERE e.id=execution_operations.execution_session_id AND e.user_id=$2 AND e.session_hash=$4 AND e.revision=execution_operations.session_revision AND e.state='opening')`, id, actor.ID, conversation, secrets.Hash(token))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrExecution
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.file_undo.dispatched", fmt.Sprint(id), auth.UserAudit(actor.ID, "dispatched", "manual_file_undo")); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *ExecutionService) failPreparedFileUndo(actor *auth.User, id idgen.ID, code string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, _ := json.Marshal(map[string]any{"execution_id": id, "status": "failed", "outcome_known": true, "code": code})
	changed, err := tx.ExecContext(ctx, `UPDATE execution_operations SET status='failed',encrypted_result=$2,finished_at=now() WHERE id=$1 AND status='prepared' AND undo_of_operation_id IS NOT NULL`, id, s.vault.Seal("execution-result:"+fmt.Sprint(id), result))
	if err != nil {
		return err
	}
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.file_undo.failed", fmt.Sprint(id), auth.UserAudit(actor.ID, "failed", code)); err != nil {
		return err
	}
	return tx.Commit()
}

// Archiving or changing AI policy does not revoke a person's manual access.
func (s *ExecutionService) fileUndoIdentity(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) (Mode, idgen.Long, error) {
	if err := s.identity(ctx, actor, token); err != nil {
		return "", 0, err
	}
	var mode Mode
	var version idgen.Long
	err := s.db.QueryRowContext(ctx, `SELECT execution_mode,execution_policy_version FROM ai_conversations WHERE id=$1 AND user_id=$2`, conversation, actor.ID).Scan(&mode, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, authz.ErrNotFound
	}
	return mode, version, err
}

func (s *ExecutionService) FileUndo(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) (FileUndoView, error) {
	if _, _, err := s.fileUndoIdentity(ctx, actor, token, conversation); err != nil {
		return FileUndoView{}, err
	}
	return s.fileUndo(ctx, actor, token, conversation, id, true)
}

func (s *ExecutionService) FileUndoRequest(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, requestID string) (FileUndoView, error) {
	if _, _, err := s.fileUndoIdentity(ctx, actor, token, conversation); err != nil {
		return FileUndoView{}, err
	}
	request, err := uuid.Parse(requestID)
	if err != nil || request == uuid.Nil {
		return FileUndoView{}, executionFailure("file_undo_invalid_request", "撤销请求无效")
	}
	return s.fileUndoRequest(ctx, actor, token, conversation, request.String(), true)
}

func (s *ExecutionService) fileUndoRequest(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, request string, reconcile bool) (FileUndoView, error) {
	var id idgen.ID
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM execution_operations WHERE user_id=$1 AND conversation_id=$2 AND undo_request_id=$3`, actor.ID, conversation, request).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return FileUndoView{}, authz.ErrNotFound
		}
		return FileUndoView{}, err
	}
	return s.fileUndo(ctx, actor, token, conversation, id, reconcile)
}

func (s *ExecutionService) fileUndo(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID, reconcile bool) (FileUndoView, error) {
	var view FileUndoView
	var encryptedRequest, encryptedResult []byte
	if err := s.db.QueryRowContext(ctx, `SELECT id,undo_of_operation_id,undo_request_id::text,status,encrypted_request,encrypted_result FROM execution_operations
WHERE id=$1 AND user_id=$2 AND conversation_id=$3 AND undo_of_operation_id IS NOT NULL`, id, actor.ID, conversation).Scan(&view.ID, &view.SourceOperationID, &view.RequestID, &view.Status, &encryptedRequest, &encryptedResult); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return view, authz.ErrNotFound
		}
		return view, err
	}
	plain, err := s.vault.Open(operationAAD(id), encryptedRequest)
	if err != nil {
		return view, err
	}
	var sealed sealedExecution
	err = json.Unmarshal(plain, &sealed)
	clear(plain)
	if err != nil || sealed.FileUndo == nil || sealed.FileUndo.SourceOperationID != view.SourceOperationID || sealed.FileUndo.RequestID != view.RequestID {
		return view, ErrExecution
	}
	if err := s.resource(ctx, actor, token, sealed.Binding); err != nil {
		return view, err
	}
	if reconcile && view.Status == "prepared" {
		s.mu.Lock()
		item := s.sessions[sealed.Binding.ID]
		active := item != nil && item.fileUndoActive
		s.mu.Unlock()
		if !active {
			// A failed preflight may have outlived a transient storage failure.
			// Resolve its ledger only; this path cannot dispatch a file write.
			if err := s.failPreparedFileUndo(actor, id, "file_undo_interrupted"); err != nil {
				return view, err
			}
			return s.fileUndo(ctx, actor, token, conversation, id, false)
		}
	}
	view.FileDiff = executionFileDiff(sealed)
	var result []byte
	if len(encryptedResult) != 0 {
		result, err = s.vault.Open("execution-result:"+fmt.Sprint(id), encryptedResult)
		if err != nil {
			return view, err
		}
		defer clear(result)
	}
	// A live worker owns its session lock. Only an abandoned running record or
	// an unknown result may be reconciled, always by the original receipt ID.
	canReconcile := reconcile && (view.Status == "unknown" || view.Status == "running") && s.hub != nil
	var retainedSession *managedExecution
	if canReconcile {
		s.mu.Lock()
		item := s.sessions[sealed.Binding.ID]
		s.mu.Unlock()
		if item != nil {
			if item.op.TryLock() {
				retainedSession = item
				defer item.op.Unlock()
			} else {
				canReconcile = false
			}
		}
	}
	if canReconcile {
		response, exchangeErr := s.hub.ExchangeExecution(ctx, sealed.Binding.AgentID, execution.Request{Action: "manage_result", Instance: sealed.Binding.Instance, Session: sealed.Binding.RemoteID, Management: &execution.ManagementRequest{ID: fmt.Sprint(id)}})
		if exchangeErr == nil && response.Management != nil && response.Management.OutcomeKnown {
			encoded, status, err := s.retainedManagementResult(actor, id, sealed, response.Management, result)
			if err != nil {
				if errors.Is(err, ErrExecution) {
					// Another authorized poll may already have stored this receipt.
					return s.fileUndo(ctx, actor, token, conversation, id, false)
				}
				return view, err
			}
			defer clear(encoded)
			result, view.Status = encoded, status
			if retainedSession != nil && status != "unknown" {
				s.retire(retainedSession, "manual_file_undo_reconciled")
			}
		}
	}
	if len(result) != 0 {
		var data struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(result, &data); err != nil {
			return view, err
		}
		view.Code = data.Code
	}
	return view, nil
}

// Footer refreshes expose associated status without adding an undo to the old
// turn's file ledger, changing its net diff, or making a remote mutation.
func (s *ExecutionService) attachFileUndos(ctx context.Context, actor *auth.User, conversation idgen.ID, changes []ExecutionFileChange) error {
	if len(changes) == 0 {
		return nil
	}
	args := []any{actor.ID, conversation}
	placeholders := make([]string, len(changes))
	indices := make(map[idgen.ID]int, len(changes))
	for i := range changes {
		args = append(args, changes[i].OperationID)
		placeholders[i] = fmt.Sprintf("$%d", len(args))
		indices[changes[i].OperationID] = i
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (undo_of_operation_id) id,undo_of_operation_id,undo_request_id::text,status,encrypted_result
FROM execution_operations WHERE user_id=$1 AND conversation_id=$2 AND undo_of_operation_id IN (`+strings.Join(placeholders, ",")+`)
ORDER BY undo_of_operation_id,id DESC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var view FileUndoView
		var encrypted []byte
		if err := rows.Scan(&view.ID, &view.SourceOperationID, &view.RequestID, &view.Status, &encrypted); err != nil {
			return err
		}
		if len(encrypted) != 0 {
			plain, err := s.vault.Open("execution-result:"+fmt.Sprint(view.ID), encrypted)
			if err != nil {
				return err
			}
			var result struct {
				Code string `json:"code"`
			}
			err = json.Unmarshal(plain, &result)
			clear(plain)
			if err != nil {
				return err
			}
			view.Code = result.Code
		}
		changes[indices[view.SourceOperationID]].Undo = &view
	}
	return rows.Err()
}
