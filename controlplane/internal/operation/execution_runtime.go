package operation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

func decodeExecution(raw json.RawMessage) (ExecutionRequest, error) {
	var request ExecutionRequest
	if len(raw) == 0 || len(raw) > 64*1024 {
		return request, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || request.AgentID != "" || request.LibraryID != 0 || request.LibraryName != "" || request.LibraryOriginHost != 0 || request.Registration != nil || request.WorkspaceArguments != nil {
		return request, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return request, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	if utf8.RuneCountInString(request.Description) > 256 || utf8.RuneCountInString(request.Reason) > 1024 {
		return request, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	return request, nil
}

// reserveSession returns with item.op locked. Its creator owns the initial
// action before the session can be observed by other calls or the reaper.
func (s *ExecutionService) reserveSession(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, request ExecutionRequest) (*managedExecution, error) {
	return s.reserveSessionFor(ctx, panelOwner(actor, token, conversation), request)
}

func (s *ExecutionService) reserveSessionFor(ctx context.Context, owner executionOwner, request ExecutionRequest) (*managedExecution, error) {
	actor := owner.actor
	if request.SessionID != 0 || request.Command != "" || request.SQL != "" {
		return nil, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	b := executionBinding{ExecutionSessionView: ExecutionSessionView{ID: s.ids.NewID(), Transport: request.Transport, CWD: request.CWD, State: "opening", Revision: 1}}
	switch request.Transport {
	case "agent", "ssh":
		if request.HostID <= 0 || request.DatabaseID != 0 || request.CWD == "" || strings.ContainsRune(request.CWD, 0) {
			return nil, executionFailure("invalid_execution_arguments", "执行参数无效")
		}
		b.Resource = ResourceRef{Kind: "host", ID: request.HostID}
		if err := s.checkOwner(ctx, owner, b); err != nil {
			return nil, err
		}
		if err := s.db.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1", request.HostID).Scan(&b.Name); err != nil {
			return nil, authz.ErrNotFound
		}
		if request.Transport == "agent" {
			if request.ConnectionID != 0 {
				return nil, executionFailure("invalid_execution_arguments", "执行参数无效")
			}
			if err := s.db.QueryRowContext(ctx, "SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NULL ORDER BY created_at DESC LIMIT 1", request.HostID).Scan(&b.AgentID); err != nil {
				return nil, ErrExecution
			}
			var err error
			b.Instance, b.Shell, err = s.hub.ExecutionProfile(b.AgentID)
			if err != nil {
				return nil, err
			}
			if !shellDirectoryAbsolute(b.Shell, request.CWD) {
				return nil, executionFailure("invalid_execution_arguments", "执行参数无效")
			}
			b.RemoteID = strings.ReplaceAll(uuid.NewString(), "-", "")
		} else {
			if !path.IsAbs(request.CWD) {
				return nil, executionFailure("invalid_execution_arguments", "执行参数无效")
			}
			var err error
			b.SSH, err = s.ssh.ExecutionTarget(ctx, actor, request.HostID, request.ConnectionID)
			if err != nil {
				return nil, err
			}
		}
	case "database":
		if request.DatabaseID <= 0 || request.HostID != 0 || request.ConnectionID != 0 || request.CWD != "" {
			return nil, executionFailure("invalid_execution_arguments", "执行参数无效")
		}
		b.Resource = ResourceRef{Kind: "database", ID: request.DatabaseID}
		b.DatabaseWrite = true
		if err := s.checkOwner(ctx, owner, b); err != nil {
			return nil, err
		}
		if err := s.db.QueryRowContext(ctx, "SELECT name,version,engine,jdbc_driver_id FROM database_connections WHERE id=$1 AND NOT archived", request.DatabaseID).Scan(&b.Name, &b.DatabaseVersion, &b.DatabaseEngine, &b.DatabaseJDBCDriverID); err != nil {
			return nil, authz.ErrNotFound
		}
	default:
		return nil, executionFailure("unsupported_transport", "不支持的连接方式")
	}
	item := &managedExecution{owner: actor.ID, login: owner.login(), conversation: owner.conversation, direct: owner.direct, binding: b, touched: time.Now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	count := 0
	for _, existing := range s.sessions {
		if existing.owner == actor.ID {
			count++
		}
	}
	if len(s.sessions) >= 128 || count >= 16 {
		return nil, executionFailure("execution_capacity", "执行会话数量已达上限")
	}
	item.op.Lock()
	s.sessions[b.ID] = item
	return item, nil
}

func shellDirectoryAbsolute(shell, cwd string) bool {
	if shell != execution.PowerShell {
		return path.IsAbs(cwd)
	}
	// The control plane may run on a different OS from the Agent.
	cwd = strings.ReplaceAll(cwd, "\\", "/")
	if strings.HasPrefix(cwd, "//") {
		parts := strings.SplitN(cwd[2:], "/", 3)
		return len(parts) >= 2 && parts[0] != "" && parts[1] != ""
	}
	if len(cwd) < 3 || cwd[1:3] != ":/" {
		return false
	}
	drive := cwd[0] | 0x20
	return drive >= 'a' && drive <= 'z'
}

func (s *ExecutionService) lockSession(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) (*managedExecution, error) {
	item, err := s.lockSessionFor(panelOwner(actor, token, conversation), id)
	if !errors.Is(err, authz.ErrNotFound) {
		return item, err
	}
	// A missing in-memory session alone proves neither ownership nor expiry.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var encrypted []byte
	if s.db.QueryRowContext(ctx, `SELECT encrypted_binding FROM execution_sessions
WHERE id=$1 AND user_id=$2 AND conversation_id=$3 AND transport IN ('agent','ssh') AND state IN ('closed','lost')`, id, actor.ID, conversation).Scan(&encrypted) != nil {
		return nil, err
	}
	plain, openErr := s.vault.Open("execution-session:"+fmt.Sprint(id), encrypted)
	if openErr != nil {
		return nil, openErr
	}
	defer clear(plain)
	var b executionBinding
	if json.Unmarshal(plain, &b) != nil || !b.IdleExpired || s.resource(ctx, actor, token, b) != nil {
		return nil, err
	}
	return nil, executionFailure("execution_session_expired", "Shell 已因空闲超时关闭，本次请求未执行。请重新建立连接并确认目录和环境。")
}

func (s *ExecutionService) lockSessionFor(owner executionOwner, id idgen.ID) (*managedExecution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item := s.sessions[id]
	if !owner.owns(item) {
		return nil, authz.ErrNotFound
	}
	// Serialize admission with the idle snapshot, never with its database queries.
	if !item.op.TryLock() {
		return nil, executionFailure("execution_busy", "执行会话正忙")
	}
	return item, nil
}

func executionRisk(mode Mode, action string, request ExecutionRequest, binding executionBinding) Risk {
	if IsWorkspaceTool(action) {
		return workspaceRisk(action, mode, request, binding)
	}
	if action == "asset_import_file" && request.LibraryOriginHost != 0 && request.LibraryOriginHost != binding.Resource.ID {
		return Risk{Approval: true, Mandatory: true, Level: "medium", Code: "cross_asset_copy"}
	}
	if action == "personal_copy_file" {
		if request.PersonalCopy == nil {
			return Risk{Denied: true, Code: "invalid_copy_proposal"}
		}
		if request.PersonalCopy.Direction == fileaccess.SpaceToAsset {
			if request.PersonalSource == nil || request.PersonalSource.Version == "" {
				return Risk{Denied: true, Code: "personal_access_required"}
			}
			if origin := request.PersonalSource.OriginHost; origin > 0 && origin != binding.Resource.ID {
				return Risk{Approval: true, Mandatory: true, Level: "medium", Code: "cross_asset_copy"}
			}
		}
		return Risk{}
	}
	if action == "get_execution_status" || action == "get_database_session_context" {
		return Risk{}
	}
	if action == "query_sql" || action == "execute_sql" {
		if action == "execute_sql" && binding.TransactionState == "failed" {
			return Risk{Denied: true, Code: "execution_failed"}
		}
		return executionSQLRisk(mode, action, request, binding, nil)
	}
	if action == "execute_shell" {
		return shellExecutionRisk(mode, request, binding)
	}
	if action == "open_execution_session" || action == "close_execution_session" && binding.Transport != "database" {
		return Risk{}
	}
	if action == "commit_transaction" || action == "rollback_transaction" || action == "close_execution_session" {
		return transactionLifecycleRisk(mode, action, binding.TransactionState, nil)
	}
	return ordinaryExecutionRisk(mode)
}

// Bind Panel-only tools to the exact arguments of a live user turn.
func (s *ExecutionService) verifyInteractiveCall(ctx context.Context, owner executionOwner, tool idgen.ID, action string, raw []byte) error {
	var encrypted []byte
	err := s.db.QueryRowContext(ctx, `SELECT tc.encrypted_arguments FROM ai_tool_calls tc JOIN ai_turns t ON t.id=tc.turn_id
 JOIN ai_conversations c ON c.id=t.conversation_id
 WHERE tc.id=$1 AND tc.name=$2 AND tc.status='running' AND t.source='user' AND t.status='running'
 AND c.id=$3 AND c.user_id=$4 AND t.user_id=c.user_id AND NOT c.archived AND c.tool_version=$5`, tool, action, owner.conversation, owner.actor.ID, InlineSessionToolVersion).Scan(&encrypted)
	if err != nil {
		return authz.ErrDenied
	}
	stored, err := s.vault.Open(fmt.Sprintf("ai-tool-args:%d", tool), encrypted)
	defer clear(stored)
	if err != nil || !bytes.Equal(stored, raw) {
		return ErrExecution
	}
	return nil
}

func (s *ExecutionService) Execute(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, action string, raw json.RawMessage, emit func(ApprovalView) error) (ExecutionOutcome, error) {
	var outcome ExecutionOutcome
	if !IsExecutionTool(action) {
		return outcome, ErrExecution
	}
	if hostManagementAction(action) {
		return s.executeHostManagement(ctx, actor, token, conversation, tool, action, raw, emit)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	mode, version, err := s.toolMode(ctx, actor, token, conversation, tool)
	if err != nil {
		return outcome, err
	}
	if action == "list_background_executions" {
		var args map[string]json.RawMessage
		if len(raw) > 16*1024 || json.Unmarshal(raw, &args) != nil || args == nil || len(args) != 0 {
			return outcome, executionFailure("invalid_execution_arguments", "后台执行列表不接受参数")
		}
		items, err := s.BackgroundExecutions(ctx, actor, token, conversation)
		if err != nil {
			return outcome, err
		}
		for _, item := range items {
			outcome.Refs = append(outcome.Refs, item.resource)
		}
		outcome.Data, err = json.Marshal(struct {
			Executions []BackgroundExecutionSummary `json:"executions"`
		}{Executions: items})
		return outcome, err
	}
	if action == privateInputTool {
		return s.requestInput(ctx, actor, token, conversation, tool, raw)
	}
	if action == accessRequest {
		return s.requestPersonalAccess(ctx, actor, token, conversation, tool, emit)
	}
	if action == "personal_read_file" {
		return s.readGranted(ctx, actor, conversation, tool, raw)
	}
	if action == "personal_copy_list" {
		return s.listCopyDirectory(ctx, actor, token, conversation, tool, raw)
	}
	var request ExecutionRequest
	workspace := IsWorkspaceTool(action)
	assetTransfer := IsAssetTransfer(action)
	if assetTransfer {
		request, err = assetTransferRequest(action, raw, mode)
		if err != nil {
			return outcome, err
		}
	} else if workspace {
		request, err = workspaceRequest(action, raw, mode)
		if err != nil {
			return outcome, err
		}
	} else if action == "personal_copy_file" {
		order, ok := fileaccess.ParsePersonalCopy(raw)
		if !ok {
			return outcome, executionFailure("invalid_copy_proposal", "请指定本人空间的文件和一个资产连接上的文件")
		}
		request.PersonalCopy = &order
	} else {
		request, err = decodeExecution(raw)
		if err != nil {
			return outcome, err
		}
		if (action != "execute_shell" && (request.Background || executionHasFields(raw, "background"))) ||
			(action != "get_execution_output" && (request.Wait != nil || executionHasFields(raw, "wait"))) {
			return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
		}
		if request.InputRef != 0 || request.InputPurpose != "" || executionHasFields(raw, "private_input_ref", "input_purpose") {
			if action != "execute_shell" || request.InputRef <= 0 || request.InputPurpose == "" || !request.PrivateOutput || request.CredentialRef != 0 {
				return outcome, errPrivateInputInvalid
			}
		}
		if executionHasFields(raw, "personal_copy", "personal_source") || request.Path != "" || request.SnapshotID != 0 || request.Content != "" || executionHasFields(raw, "old_string", "new_string", "replace_all") || (request.PrivateOutput || request.CredentialRef != 0) && action != "execute_shell" || request.CredentialRef != 0 && !request.PrivateOutput {
			return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
		}
	}
	if mode != FullAccess && requiresSecretChannel(action, request) {
		const code = "secret_channel_required"
		if err := s.audit.AuditEvent(ctx, actor.Username, "execution.admission.denied", fmt.Sprint(tool), callAudit(ctx, actor.ID, "denied", code)); err != nil {
			return outcome, err
		}
		return outcome, executionFailure(code, "此操作包含凭据，需要受控秘密通道")
	}
	if action == "list_execution_targets" {
		return s.listTargets(ctx, panelOwner(actor, token, conversation), request)
	}
	if action == "get_execution_output" || action == "cancel_execution" {
		if action == "cancel_execution" {
			if handled, err := s.cancelHostManagement(ctx, actor, token, conversation, request.ExecutionID); handled || err != nil {
				if err != nil {
					return outcome, err
				}
				result, _, err := s.hostManagementOutput(ctx, actor, token, conversation, request.ExecutionID)
				return result, err
			}
		}
		if action == "get_execution_output" {
			if result, handled, err := s.hostManagementOutput(ctx, actor, token, conversation, request.ExecutionID); handled || err != nil {
				return result, err
			}
		}
		return s.executionOutput(ctx, actor, token, conversation, request, action == "cancel_execution")
	}
	if request.ExecutionID != 0 {
		return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	var toolVersion int
	if err := s.db.QueryRowContext(ctx, "SELECT tool_version FROM ai_conversations WHERE id=$1 AND user_id=$2 AND NOT archived", conversation, actor.ID).Scan(&toolVersion); err != nil {
		return outcome, err
	}
	if request.PrivateOutput && toolVersion < 6 {
		return outcome, executionFailure("unsupported_execution_action", "请在新对话中使用私密结果交付")
	}
	missingReason := strings.TrimSpace(request.Reason) == ""
	shellReasonOptional := toolVersion == InlineSessionToolVersion && action == "execute_shell" && mode == FullAccess
	if !workspace && !assetTransfer && toolVersion >= 5 && action != "personal_copy_file" && action != "get_execution_status" && action != "get_database_session_context" &&
		(strings.TrimSpace(request.Description) == "" || missingReason && !shellReasonOptional) {
		return outcome, executionFailure("execution_intent_required", "请提供操作目的与执行原因")
	}
	if action == "query_sql" || action == "get_database_session_context" {
		if toolVersion < 4 || (toolVersion > 9 && !SupportsPersonalCopy(toolVersion)) {
			return outcome, executionFailure("unsupported_execution_action", "此会话不支持该工具")
		}
	}
	if toolVersion == InlineSessionToolVersion && action == "open_execution_session" {
		return outcome, executionFailure("unsupported_execution_action", "请在首次操作中指定目标")
	}
	target, first, err := firstSessionTarget(toolVersion, action, raw, request)
	if err != nil {
		return outcome, err
	}
	var item *managedExecution
	oneShot := workspace || assetTransfer || action == "query_sql" || action == "personal_copy_file"
	newSession := oneShot || action == "open_execution_session"
	if assetTransfer {
		item, err = s.assetTransferSession(ctx, panelOwner(actor, token, conversation), tool, action, raw, &request)
	} else if workspace {
		item, err = s.workspaceSession(ctx, panelOwner(actor, token, conversation), tool, action, raw, &request)
	} else if action == "personal_copy_file" {
		item, err = s.personalCopySession(ctx, actor, conversation, tool, &request)
	} else if action == "query_sql" {
		item, err = s.newQuerySession(ctx, panelOwner(actor, token, conversation), request)
	} else if first {
		item, err = s.reserveSession(ctx, actor, token, conversation, target)
	} else if newSession {
		item, err = s.reserveSession(ctx, actor, token, conversation, request)
	} else {
		item, err = s.lockSession(ctx, actor, token, conversation, request.SessionID)
	}
	if err != nil {
		return outcome, err
	}
	if oneShot {
		// One-shot operations create a private item outside the session registry.
		item.op.Lock()
	}
	locked := true
	defer func() {
		if locked {
			item.op.Unlock()
		}
	}()
	dispatched := false
	if first {
		defer func() {
			if !dispatched {
				s.discardFirstSession(item)
			}
		}()
	} else if newSession {
		defer func() {
			if !dispatched {
				s.discardOpening(item)
			}
		}()
	}
	if !newSession && !first && item.binding.State != "active" && action != "get_execution_status" && action != "get_database_session_context" && action != "close_execution_session" {
		return outcome, executionFailure("execution_session_lost", "执行会话已失效")
	}
	if err := s.resource(ctx, actor, token, item.binding); err != nil {
		return outcome, err
	}
	if s.hub != nil && item.binding.Transport == "agent" && action != "get_execution_status" && action != "close_execution_session" && s.hub.Updating(item.binding.AgentID) {
		return outcome, agentapi.ErrAgentUpdating
	}
	if request.PrivateOutput {
		if request.InputRef != 0 {
			if _, err := s.resolveInput(ctx, actor, token, conversation, request, item.binding, false); err != nil {
				return outcome, err
			}
		}
		if item.binding.Transport != "agent" {
			return outcome, executionFailure("execution_unsupported", "私密结果交付需要原 Agent 会话")
		}
		if item.binding.Shell == execution.PowerShell {
			return outcome, executionFailure("execution_unsupported", "PowerShell 会话不支持私密输出")
		}
		instance, err := s.hub.ManagementExecutionInstance(item.binding.AgentID)
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			return outcome, err
		}
		if err != nil || instance != item.binding.Instance {
			return outcome, executionFailure("execution_unsupported", "私密结果交付需要更新后的原 Agent 会话")
		}
	}
	if item.job != nil && item.job.isActive() {
		if action == "get_execution_status" {
			if err := s.audit.AuditEvent(ctx, actor.Username, "execution.output.read", fmt.Sprint(item.job.id), callAudit(ctx, actor.ID, "requested", "")); err != nil {
				return outcome, err
			}
			view := item.job.snapshot()
			return ExecutionOutcome{Data: view.Result, Refs: []ResourceRef{item.binding.Resource}, Stop: view.Status == "unknown"}, nil
		}
		return outcome, executionFailure("execution_busy", "执行会话正忙，请查询或取消原任务")
	}
	if action == "execute_shell" && item.binding.Transport == "agent" {
		instance, err := s.hub.BackgroundExecutionInstance(item.binding.AgentID)
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			return outcome, err
		}
		if err != nil || instance != item.binding.Instance {
			return outcome, executionFailure("execution_unsupported", "Agent 不支持后台执行或原进程已变化")
		}
	}
	if !newSession && !first && (request.Transport != "" || request.HostID != 0 || request.DatabaseID != 0 || request.ConnectionID != 0 || request.CWD != "") {
		return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	if (action == "execute_shell" && (item.binding.Transport == "database" || request.Command == "" || request.SQL != "")) || (action == "execute_sql" && (item.binding.Transport != "database" || request.SQL == "" || request.Command != "")) {
		return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	if (action == "begin_transaction" || action == "commit_transaction" || action == "rollback_transaction" || action == "get_database_session_context") && item.binding.Transport != "database" {
		return outcome, executionFailure("unsupported_execution_action", "此连接不支持事务")
	}
	if action != "execute_shell" && !workspace && request.Command != "" || (action != "execute_sql" && action != "query_sql") && request.SQL != "" {
		return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	request.SessionID = item.binding.ID
	if action == "get_execution_status" && item.binding.ExecutionID != 0 && item.job != nil && !item.job.isActive() {
		// The retained command's result and terminal status were committed
		// together. Reuse that authorized fact instead of deriving success from
		// an exit code or treating a confirmed cancellation as completion.
		return s.executionOutput(ctx, actor, token, conversation, ExecutionRequest{ExecutionID: item.binding.ExecutionID}, false)
	}
	if action == "execute_shell" && (strings.TrimSpace(request.Command) == "" || strings.ContainsRune(request.Command, 0)) {
		return outcome, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	if first {
		if err := s.openFirstSession(ctx, actor, token, conversation, tool, item, action, mode, version); err != nil {
			return outcome, err
		}
	}
	if item.database != nil {
		item.binding.DatabaseRevision, item.binding.TransactionState = item.database.Snapshot()
	}
	risk := executionRisk(mode, action, request, item.binding)
	var sqlFacts *dbworkspace.ExecutionSQLFacts
	if action == "execute_sql" && mode != FullAccess && !risk.Denied {
		facts, err := item.database.InspectSQL(ctx, actor, token, request.SQL)
		if err != nil {
			if errors.Is(err, dbworkspace.ErrSQLBatch) {
				return outcome, executionFailure("sql_batch_separate_required", "请拆分执行语句并分别重新准备")
			}
			if errors.Is(err, dbworkspace.ErrSQLResourceScope) {
				return outcome, executionFailure("sql_resource_scope_unavailable", "该操作的实际目标授权尚未核实")
			}
			if errors.Is(err, dbworkspace.ErrQueryCapability) {
				return outcome, executionFailure("sql_query_capability_unavailable", "原会话查询的对象保护暂不可用")
			}
			return outcome, err
		}
		sqlFacts = &facts
		risk = executionSQLRisk(mode, action, request, item.binding, sqlFacts)
	}
	if shellReasonOptional && missingReason && (risk.Approval || risk.Mandatory) {
		return outcome, executionFailure("execution_intent_required", "此操作需要批准，请提供执行原因")
	}
	var transaction *ReviewTransactionSummary
	if item.database != nil && (action == "commit_transaction" || action == "rollback_transaction" || action == "close_execution_session") {
		if mode != FullAccess && (item.binding.TransactionState == "transaction" || item.binding.TransactionState == "failed") {
			transaction, err = s.transactionSummary(ctx, actor, conversation, item.binding.ID)
			if err != nil {
				return outcome, err
			}
		}
		risk = transactionLifecycleRisk(mode, action, item.binding.TransactionState, transaction)
	}
	sealed := sealedExecution{Action: action, Request: request, Binding: item.binding, PolicyVersion: version,
		Review: s.reviewConfiguration(ctx, mode, risk), ReviewPurpose: reviewPurpose(risk), Transaction: transaction,
		SQLFacts: sqlFacts, PolicyRisk: &risk}
	view, err := s.prepare(ctx, actor, token, conversation, tool, sealed, mode, risk, newSession)
	if err != nil {
		return outcome, err
	}
	outcome.Refs = []ResourceRef{item.binding.Resource}
	if emit != nil {
		if err := emit(view); err != nil {
			s.cancelPrepared(view.ID)
			return outcome, err
		}
	}
	if risk.Denied {
		diagnostic := map[string]any{"denied": true, "code": risk.Code}
		if risk.Code == "sql_returning_unsupported" {
			diagnostic["message"] = dbworkspace.ErrSQLReturningUnsupported.Error()
		}
		outcome.Data, _ = json.Marshal(diagnostic)
		outcome.Failed = true
		return outcome, nil
	}
	if sealed.Review != nil && view.ReviewStatus == "reviewing" {
		go s.watch(ctx, cancel, actor, token, item.binding)
		if err := s.review(ctx, actor, token, conversation, tool, &view, sealed); err != nil {
			s.cancelPrepared(view.ID)
			return outcome, err
		}
		if emit != nil {
			if err := emit(view); err != nil {
				s.cancelPrepared(view.ID)
				return outcome, err
			}
		}
	}
	if risk.Approval {
		if err := s.await(ctx, actor, token, conversation, view.ID, item.binding); err != nil {
			s.cancelPrepared(view.ID)
			return outcome, err
		}
	}
	if err := s.consume(ctx, actor, token, conversation, view.ID, item.binding, version, request.PersonalCopy); err != nil {
		s.cancelPrepared(view.ID)
		return outcome, err
	}
	dispatched = true
	if action == "execute_shell" || action == "workspace_execute_shell" {
		job, err := s.startShellExecution(item, actor, token, conversation, view.ID, view.ToolID, sealed)
		if err != nil {
			if first {
				dispatched = false
			}
			return outcome, err
		}
		item.op.Unlock()
		locked = false
		if request.Background {
			return s.waitShellExecutionFor(ctx, job, 0)
		}
		return s.waitShellExecution(ctx, job)
	}
	go s.watch(ctx, cancel, actor, token, item.binding)
	if workspace {
		data, unknown, dispatchErr := s.workspaceFile(ctx, panelOwner(actor, token, conversation), action, request)
		item.binding.State = "closed"
		return s.completeExecution(actor, view.ID, item, action, data, unknown, dispatchErr)
	}
	data, unknown, dispatchErr := s.dispatch(ctx, actor, token, item, action, request, sealed.SQLFacts, mode, view.ID)
	if newSession && !oneShot && dispatchErr != nil {
		item.binding.State = "lost"
	}
	return s.completeExecution(actor, view.ID, item, action, data, unknown, dispatchErr)
}

func (s *ExecutionService) completeExecution(actor *auth.User, operationID idgen.ID, item *managedExecution, action string, data any, unknown bool, dispatchErr error) (ExecutionOutcome, error) {
	outcome := ExecutionOutcome{Refs: []ResourceRef{item.binding.Resource}}
	item.touched = time.Now()
	item.binding.Revision++
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := s.saveSession(saveCtx, item); err != nil {
		unknown = true
		item.binding.State = "lost"
	}
	saveCancel()
	if data == nil {
		data = map[string]any{"session": item.binding.ExecutionSessionView}
	}
	if dispatchErr != nil {
		code := ExecutionErrorCode(dispatchErr)
		if result, ok := data.(map[string]any); ok {
			if database, ok := result["result"].(dbworkspace.Result); ok && database.ErrorCode != "" {
				code = database.ErrorCode
			}
		}
		if unknown {
			code = "outcome_unknown"
		}
		data = map[string]any{"session": item.binding.ExecutionSessionView, "error": "执行失败", "code": code, "result": data}
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		unknown = true
		encoded = []byte(`{"error":"执行结果无法编码"}`)
	}
	failed := dispatchErr != nil
	status := "completed"
	if failed {
		status = "failed"
	}
	var unknownResult []byte
	if action == "personal_copy_file" || IsAssetTransfer(action) {
		unknownResult = []byte(`{"error":"重新复制前请检查目标文件","code":"outcome_unknown"}`)
	} else if IsWorkspaceTool(action) {
		unknownResult = []byte(`{"error":"请先检查工作区和目标文件，勿自动重试","code":"outcome_unknown"}`)
	}
	if unknown {
		if unknownResult != nil {
			encoded = unknownResult
		}
		status = "unknown"
	}
	if err := s.finish(actor, operationID, status, encoded); err != nil {
		unknown = true
		if unknownResult != nil {
			encoded = unknownResult
		}
	}
	if item.direct != nil && unknown {
		return directUnknown(operationID, item.binding), nil
	}
	modelResult := currentResultVersion.project(encoded, false)
	outcome.Data = modelResult
	const modelLimit = 48 * 1024
	if len(modelResult) > modelLimit && workspaceRead(action) {
		if preview := workspacePreview(action, modelResult, modelLimit); preview != nil {
			outcome.Data = preview
		}
	}
	if len(outcome.Data) > modelLimit {
		outcome.Data, _ = json.Marshal(map[string]any{
			"session":   item.binding.ExecutionSessionView,
			"truncated": true,
			"preview":   string(modelResult[:32*1024]),
		})
	}
	outcome.Failed, outcome.Stop = failed || unknown, unknown
	return outcome, nil
}

func (s *ExecutionService) watch(ctx context.Context, cancel context.CancelFunc, actor *auth.User, token string, binding executionBinding) {
	s.watchOwner(ctx, cancel, panelOwner(actor, token, 0), binding)
}

func (s *ExecutionService) watchOwner(ctx context.Context, cancel context.CancelFunc, owner executionOwner, binding executionBinding) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, stop := context.WithTimeout(ctx, 3*time.Second)
			if owner.direct == nil && owner.conversation != 0 {
				owner.token = s.jobLogin(check, owner)
			}
			err := s.checkOwner(check, owner, binding)
			if owner.direct == nil && err == nil && binding.Transport == "ssh" {
				target, targetErr := s.ssh.ExecutionTarget(check, owner.actor, binding.Resource.ID, binding.SSH.ID)
				if targetErr != nil || target.Fingerprint != binding.SSH.Fingerprint {
					err = ErrExecution
				}
			}
			stop()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

func (s *ExecutionService) listTargets(ctx context.Context, owner executionOwner, request ExecutionRequest) (ExecutionOutcome, error) {
	actor := owner.actor
	if request.SessionID != 0 || request.Transport != "" || request.ConnectionID != 0 || request.DatabaseID != 0 || request.CWD != "" || request.Command != "" || request.SQL != "" {
		return ExecutionOutcome{}, ErrExecution
	}
	b := executionBinding{ExecutionSessionView: ExecutionSessionView{Resource: ResourceRef{Kind: "host", ID: request.HostID}}}
	if err := s.checkOwner(ctx, owner, b); err != nil {
		return ExecutionOutcome{}, err
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "execution.targets.read", fmt.Sprint(request.HostID), callAudit(ctx, actor.ID, "requested", "")); err != nil {
		return ExecutionOutcome{}, err
	}
	type target struct {
		ID   idgen.ID `json:"id"`
		Name string   `json:"name"`
	}
	items := []target{}
	if s.ssh != nil {
		connections, err := s.ssh.List(ctx, actor, request.HostID)
		if err != nil {
			return ExecutionOutcome{}, err
		}
		for _, connection := range connections[:min(len(connections), 100)] {
			items = append(items, target{ID: connection.ID, Name: connection.Name})
		}
	}
	result := map[string]any{"host_id": request.HostID, "ssh_connections": items}
	var agent string
	if ok, err := s.access.CanPerformHost(ctx, actor, request.HostID, authz.AgentTerminal); err != nil {
		return ExecutionOutcome{}, err
	} else if ok {
		if owner.direct != nil {
			err = s.db.QueryRowContext(ctx, `SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NULL ORDER BY created_at DESC,id LIMIT 1`, request.HostID).Scan(&agent)
		} else {
			err = s.db.QueryRowContext(ctx, `SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NULL AND EXISTS(SELECT 1 FROM ai_conversations WHERE id=$2 AND tool_version IN ($3,$4)) ORDER BY created_at DESC,id LIMIT 1`, request.HostID, owner.conversation, PersonalCopyToolVersion, InlineSessionToolVersion).Scan(&agent)
		}
		if err == nil {
			result["agent_id"] = agent
			if s.hub != nil {
				if _, shell, err := s.hub.ExecutionProfile(agent); err == nil && shell != "" {
					result["agent_shell"] = shell
				}
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return ExecutionOutcome{}, err
		}
	}
	encoded, _ := json.Marshal(result)
	return ExecutionOutcome{Data: encoded, Refs: []ResourceRef{b.Resource}}, nil
}

func (s *ExecutionService) removeSession(item *managedExecution) {
	s.mu.Lock()
	delete(s.sessions, item.binding.ID)
	s.mu.Unlock()
}

func (s *ExecutionService) dispatch(ctx context.Context, actor *auth.User, token string, item *managedExecution, action string, request ExecutionRequest, sqlFacts *dbworkspace.ExecutionSQLFacts, mode Mode, operationID idgen.ID) (any, bool, error) {
	b := &item.binding
	if IsAssetTransfer(action) {
		b.State = "closed"
		return s.transferAsset(ctx, panelOwner(actor, token, item.conversation), operationID, *b, request)
	}
	if action == "personal_copy_file" {
		b.State = "closed"
		target := fileaccess.Target{Host: b.Resource.ID, Agent: b.AgentID, Connection: b.SSH.ID}.BindSSH(b.SSH.Fingerprint)
		result, err := s.personalFiles.CopyPersonalFile(ctx, actor, token, operationID, target, *request.PersonalCopy, request.PersonalSource)
		if err == nil && request.PersonalCopy.Direction == fileaccess.AssetToSpace {
			if err := s.grantPublished(ctx, actor, item.conversation, request.PersonalCopy.SpacePath, result.PublishedVersion); err != nil {
				return nil, true, ErrOutcomeUnknown
			}
		}
		if err != nil && result.Code != "" {
			err = executionFailure(result.Code, result.Message)
		}
		return result, result.Unknown, err
	}
	if action == "query_sql" {
		var result dbworkspace.Result
		var err error
		if item.direct != nil {
			result, err = s.databases.QueryReadOnlyDirect(ctx, actor, item.direct.databaseCheck(b.Resource), b.Resource.ID, b.DatabaseVersion, request.SQL)
		} else {
			result, err = s.databases.QueryReadOnly(ctx, actor, token, b.Resource.ID, b.DatabaseVersion, request.SQL)
		}
		b.State = "closed"
		if errors.Is(err, dbworkspace.ErrInvalid) {
			err = executionFailure("invalid_query_sql", "只读查询需要单条 SELECT 或 SHOW")
		} else if errors.Is(err, dbworkspace.ErrConflict) {
			err = executionFailure("database_connection_changed", "数据库连接已变化，请重新查询")
		} else if errors.Is(err, dbworkspace.ErrReadOnlySQL) {
			err = executionFailure("sql_read_only_side_effect", "只读查询不允许影响其他会话或改变命名锁状态")
		} else if errors.Is(err, dbworkspace.ErrQueryCapability) {
			err = executionFailure("query_capability_unavailable", "该查询超出只读工具能力，请另用执行工具审查")
		} else if errors.Is(err, dbworkspace.ErrSQLResourceScope) {
			err = executionFailure("sql_resource_scope_unavailable", "该操作的实际目标授权尚未核实")
		} else if errors.Is(err, dbworkspace.ErrSQLReturningUnsupported) {
			err = executionFailure("sql_returning_unsupported", dbworkspace.ErrSQLReturningUnsupported.Error())
		}
		return map[string]any{"result": result, "read_only": true, "isolated": true}, false, err
	}
	if action == "close_execution_session" {
		if item.database != nil {
			item.database.Close()
		}
		if b.Transport == "agent" {
			response, err := s.hub.ExchangeExecution(ctx, b.AgentID, execution.Request{Action: "close", Instance: b.Instance, Session: b.RemoteID})
			if errors.Is(err, agentapi.ErrAgentUpdating) {
				return nil, false, err
			}
			if err != nil || response.Error != "" {
				b.State = "lost"
				return nil, true, ErrOutcomeUnknown
			}
		}
		b.State = "closed"
		s.removeSession(item)
		return map[string]any{"session": b.ExecutionSessionView}, false, nil
	}
	if b.Transport == "agent" {
		wire := execution.Request{Instance: b.Instance, Session: b.RemoteID}
		switch action {
		case "open_execution_session":
			wire.Action, wire.CWD = "open", b.CWD
		case "get_execution_status":
			if b.Sequence == 0 {
				return map[string]any{"session": b.ExecutionSessionView}, false, nil
			}
			wire.Action, wire.Sequence = "result", b.Sequence
			if b.ExecutionID != 0 {
				wire.ExecutionID = fmt.Sprint(b.ExecutionID)
			}
		default:
			return nil, false, ErrExecution
		}
		response, err := s.hub.ExchangeExecution(ctx, b.AgentID, wire)
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			return nil, false, err
		}
		if err != nil {
			b.State = "lost"
			return nil, false, err
		}
		if response.Error != "" {
			if !response.Running {
				b.State = "lost"
			}
			return response, false, ErrExecution
		}
		if response.Result.CWD != "" {
			b.CWD = response.Result.CWD
		}
		b.State = "active"
		if !response.Result.StatePreserved {
			b.State = "lost"
		}

		if action == "get_execution_status" {
			if err := s.reconcileAgent(ctx, actor, *b, response.Result); err != nil {
				b.State = "lost"
				return response, true, err
			}
		}
		payload := map[string]any{"result": response.Result}
		payload["session"] = b.ExecutionSessionView
		if b.ExecutionID != 0 {
			payload["execution_id"], payload["running"] = b.ExecutionID, response.Running
		}
		return payload, false, nil
	}
	if b.Transport == "ssh" {
		if action == "open_execution_session" || action == "get_execution_status" {
			b.State = "active"
			return map[string]any{"session": b.ExecutionSessionView, "notice": execution.SSHStateNotice}, false, nil
		}
		return nil, false, ErrExecution
	}
	if b.Transport == "database" {
		if action == "get_database_session_context" {
			contextView := dbworkspace.ExecutionSessionContext{State: "lost", TransactionState: "unknown"}
			var err error
			if b.State == "active" && item.database != nil {
				if item.direct != nil {
					contextView, err = item.database.DirectContext(ctx)
				} else {
					contextView, err = item.database.ConversationContext(ctx, actor, token, item.conversation)
				}
				if errors.Is(err, authz.ErrNotFound) {
					err = nil
				}
			}
			if err == nil && contextView.State == "lost" {
				b.State = "lost"
			}
			var isolation any
			if contextView.IsolationLevel != "" {
				isolation = contextView.IsolationLevel
			}
			return map[string]any{
				"session": b.ExecutionSessionView, "transaction_state": contextView.TransactionState,
				"isolation_level": isolation, "read_only": contextView.ReadOnly,
				"observed_at": time.Now().UTC(),
			}, false, err
		}
		if action == "open_execution_session" {
			var handle *dbworkspace.ExecutionSession
			var err error
			if item.direct != nil {
				handle, err = s.databases.OpenDirectExecutionSession(ctx, actor, item.direct.databaseCheck(b.Resource), b.Resource.ID, b.DatabaseVersion)
			} else {
				handle, err = s.databases.OpenConversationSession(ctx, actor, token, item.conversation, b.Resource.ID, b.DatabaseVersion)
			}
			if err != nil {
				return nil, false, err
			}
			item.database = handle
			b.State = "active"
		}
		if item.database == nil {
			return nil, false, ErrExecution
		}
		if action == "open_execution_session" || action == "get_execution_status" {
			var state string
			b.DatabaseRevision, state = item.database.Snapshot()
			return map[string]any{"session": b.ExecutionSessionView, "transaction_state": state}, false, nil
		}
		verb := map[string]string{"execute_sql": "execute", "begin_transaction": "begin", "commit_transaction": "commit", "rollback_transaction": "rollback"}[action]
		if verb == "" {
			return nil, false, ErrExecution
		}
		fingerprint := ""
		if sqlFacts != nil {
			fingerprint = sqlFacts.Fingerprint
		}
		var result dbworkspace.Result
		var revision uint64
		var state string
		var err error
		if item.direct != nil {
			result, revision, state, err = item.database.ApplyDirect(ctx, verb, request.SQL, b.DatabaseRevision)
		} else if action == "execute_sql" && mode == FullAccess {
			result, revision, state, err = item.database.ApplyFullAccessSQL(ctx, actor, token, request.SQL, b.DatabaseRevision)
		} else {
			result, revision, state, err = item.database.ApplyWithSQLFacts(ctx, actor, token, verb, request.SQL, b.DatabaseRevision, fingerprint)
		}
		if errors.Is(err, dbworkspace.ErrSQLReturningUnsupported) {
			err = executionFailure("sql_returning_unsupported", dbworkspace.ErrSQLReturningUnsupported.Error())
		}
		b.DatabaseRevision = revision
		_, b.TransactionState = item.database.Snapshot()
		lost := state == "unknown" || state == "lost"
		if lost {
			b.State = "lost"
		}
		// A rejected statement was not sent, even if the old connection also died.
		unknown := lost && !errors.Is(err, agentapi.ErrAgentUpdating)
		return map[string]any{"session": b.ExecutionSessionView, "result": result, "transaction_state": state}, unknown, err
	}
	return nil, false, errors.New("unsupported execution transport")
}

func digestExecution(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
