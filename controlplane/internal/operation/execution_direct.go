package operation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
)

const directForegroundWait = 10 * time.Second

// These are backend actions, not free-form tool names. Scope for status,
// close and retained receipts comes from the original session or operation.
var directActions = map[string]struct {
	scope  string
	fields []string
}{
	"list_execution_targets":       {"shell", []string{"host_id"}},
	"execute_shell":                {"shell", []string{"session_id", "host_id", "transport", "connection_id", "cwd", "command"}},
	"read_file":                    {"files.read", []string{"session_id", "host_id", "cwd", "path"}},
	"edit_file":                    {"files.write", []string{"session_id", "snapshot_id", "path", "old_string", "new_string", "replace_all"}},
	"query_sql":                    {"database.read", []string{"database_id", "sql"}},
	"execute_sql":                  {"database.write", []string{"session_id", "database_id", "sql"}},
	"begin_transaction":            {"database.write", []string{"session_id", "database_id"}},
	"commit_transaction":           {"database.write", []string{"session_id"}},
	"rollback_transaction":         {"database.write", []string{"session_id"}},
	"get_database_session_context": {"database.write", []string{"session_id"}},
	"list_background_executions":   {"shell", nil},
	"get_execution_status":         {"", []string{"session_id"}},
	"close_execution_session":      {"", []string{"session_id"}},
	"get_execution_output":         {"", []string{"execution_id"}},
	"cancel_execution":             {"", []string{"execution_id"}},
}

func directScope(action string) string { return directActions[action].scope }

func executionFields(raw json.RawMessage, allowed []string) (map[string]bool, bool) {
	if len(raw) > 64*1024 || !validFileJSONEncoding(raw) {
		return nil, false
	}
	// Reject aliases, duplicate keys and even empty private/approval fields.
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, _ := key.(string)
		var value json.RawMessage
		if err != nil || seen[name] || !slices.Contains(allowed, name) || d.Decode(&value) != nil || string(value) == "null" {
			return nil, false
		}
		seen[name] = true
	}
	return seen, true
}

func decodeDirect(action string, raw json.RawMessage) (ExecutionRequest, error) {
	var r ExecutionRequest
	definition, ok := directActions[action]
	if !ok {
		return r, executionFailure("unsupported_execution_action", "不支持此操作")
	}
	invalid := executionFailure("invalid_execution_arguments", "执行参数无效")
	if _, ok := executionFields(raw, definition.fields); !ok {
		return r, invalid
	}
	r, err := decodeExecution(raw)
	if err != nil {
		return r, err
	}
	switch action {
	case "list_execution_targets":
		if r.HostID <= 0 {
			return r, invalid
		}
	case "get_execution_output", "cancel_execution":
		if r.ExecutionID <= 0 {
			return r, invalid
		}
	case "execute_shell":
		if strings.TrimSpace(r.Command) == "" || strings.ContainsRune(r.Command, 0) {
			return r, invalid
		}
	case "execute_sql", "query_sql":
		if strings.TrimSpace(r.SQL) == "" || strings.ContainsRune(r.SQL, 0) {
			return r, invalid
		}
	}
	return r, nil
}

// ExecuteDirect admits an authenticated external call without a chat turn,
// execution mode, review or per-operation approval. The durable operation ID
// is the transport's unique server-generated call ID.
func (s *ExecutionService) ExecuteDirect(ctx context.Context, call DirectCall, action string, raw json.RawMessage) (ExecutionOutcome, error) {
	var outcome ExecutionOutcome
	if s == nil || s.vault == nil || call.Actor == nil || call.Actor.ID <= 0 || call.GrantID <= 0 || call.WorkID <= 0 || call.CallID <= 0 || call.Check == nil {
		return outcome, authz.ErrDenied
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	request, err := decodeDirect(action, raw)
	if err != nil {
		return outcome, err
	}
	actor := *call.Actor
	call.Actor = &actor
	owner := executionOwner{actor: call.Actor, direct: &directAccess{DirectCall: call, scope: directScope(action)}}
	switch action {
	case "list_execution_targets":
		outcome, err = s.listTargets(ctx, owner, request)
		if err != nil {
			return ExecutionOutcome{}, err
		}
		binding := executionBinding{ExecutionSessionView: ExecutionSessionView{Resource: ResourceRef{Kind: "host", ID: request.HostID}}}
		if err := s.checkOwner(ctx, owner, binding); err != nil {
			return ExecutionOutcome{}, err
		}
		return outcome, nil
	case "list_background_executions":
		if err := owner.direct.check(ctx, ResourceRef{}); err != nil {
			return outcome, err
		}
		items, err := s.backgroundExecutions(ctx, owner)
		if err != nil {
			return outcome, err
		}
		for _, item := range items {
			outcome.Refs = append(outcome.Refs, item.resource)
		}
		if err := owner.direct.check(ctx, ResourceRef{}); err != nil {
			return ExecutionOutcome{}, err
		}
		outcome.Data, err = json.Marshal(map[string]any{"executions": items})
		return outcome, err
	case "get_execution_output", "cancel_execution":
		if action == "cancel_execution" {
			if _, err := s.cancelHostManagementFor(ctx, owner, request.ExecutionID); err != nil {
				return outcome, err
			}
		}
		if result, handled, err := s.hostManagementOutputFor(ctx, owner, request.ExecutionID); handled || err != nil {
			return result, err
		}
		return s.executionOutputFor(ctx, owner.withScope("shell"), request, action == "cancel_execution")
	}

	target, first, err := firstSessionTarget(InlineSessionToolVersion, action, raw, request)
	if err != nil {
		return outcome, err
	}
	var item *managedExecution
	switch {
	case action == "query_sql":
		if s.databases == nil {
			return outcome, dbworkspace.ErrUnavailable
		}
		item, err = s.newQuerySession(ctx, owner, request)
		if err == nil {
			item.op.Lock()
		}
	case first:
		if target.Transport == "database" && s.databases == nil || target.Transport == "ssh" && s.ssh == nil || target.Transport == "agent" && s.hub == nil {
			return outcome, executionFailure("execution_unsupported", "所选连接方式不可用")
		}
		item, err = s.reserveSessionFor(ctx, owner, target)
	default:
		item, err = s.lockSessionFor(owner, request.SessionID)
	}
	if err != nil {
		return outcome, err
	}
	locked, started := true, false
	defer func() {
		if first && !started {
			s.discardFirstSession(item)
		} else if action == "query_sql" && !started {
			s.discardOpening(item)
		}
		if locked {
			item.op.Unlock()
		}
	}()
	switch action {
	case "get_execution_status", "close_execution_session":
		owner = owner.withScope(item.direct.scope)
	case "edit_file":
		if item.direct.scope != "files.read" {
			return outcome, authz.ErrDenied
		}
	default:
		if owner.direct.scope != item.direct.scope {
			return outcome, authz.ErrDenied
		}
	}
	if err := s.checkOwner(ctx, owner, item.binding); err != nil {
		return outcome, err
	}
	if !first && item.binding.State != "active" && action != "get_execution_status" && action != "close_execution_session" && action != "get_database_session_context" {
		return outcome, executionFailure("execution_session_lost", "执行会话已失效")
	}
	if action == "get_execution_status" && item.job != nil {
		if !item.job.isActive() {
			return s.executionOutputFor(ctx, owner, ExecutionRequest{ExecutionID: item.job.id}, false)
		}
		if err := s.audit.AuditEvent(ctx, actor.Username, "execution.output.read", fmt.Sprint(item.job.id), callAudit(ctx, actor.ID, "requested", "")); err != nil {
			return outcome, err
		}
		view := item.job.snapshot()
		if err := s.checkOwner(ctx, owner, item.binding); err != nil {
			return outcome, err
		}
		return ExecutionOutcome{Data: view.Result, Refs: []ResourceRef{item.binding.Resource}, Stop: view.Status == "unknown"}, nil
	}
	if item.job != nil && item.job.isActive() {
		return outcome, executionFailure("execution_busy", "执行会话正忙，请查询或取消原任务")
	}

	request.SessionID = item.binding.ID
	sealed := sealedExecution{Action: action, Request: request, Binding: item.binding, ResultVersion: currentResultVersion}
	if err := s.prepareDirect(ctx, item, &sealed); err != nil {
		return outcome, err
	}
	if first {
		if err := s.openDirect(ctx, owner, item, action); err != nil {
			return outcome, err
		}
	}
	if item.database != nil {
		item.binding.DatabaseRevision, item.binding.TransactionState = item.database.Snapshot()
	}
	sealed.Binding = item.binding
	if err := s.admitDirect(ctx, owner, sealed); err != nil {
		return outcome, err
	}
	if err := s.checkOwner(ctx, owner, item.binding); err != nil {
		_ = s.finish(call.Actor, call.CallID, "failed", []byte(`{"code":"access_denied"}`))
		return outcome, err
	}
	started = true
	if action == "execute_shell" {
		var job *shellExecutionJob
		job, err = s.startShellExecution(item, call.Actor, "", 0, call.CallID, 0, sealed)
		if err != nil {
			started = false
			return outcome, err
		}
		item.op.Unlock()
		locked = false
		outcome, err = s.waitShellExecutionFor(ctx, job, directForegroundWait)
	} else {
		go s.watchOwner(ctx, cancel, owner, sealed.Binding)
		if hostManagementAction(action) {
			outcome, err = s.runHostManagement(ctx, call.Actor, "", item, call.CallID, sealed, first)
		} else {
			data, unknown, dispatchErr := s.dispatch(ctx, call.Actor, "", item, action, request, nil, "", call.CallID)
			outcome, err = s.completeExecution(call.Actor, call.CallID, item, action, data, unknown, dispatchErr)
		}
	}
	// The session lock may already have passed to the shell worker. Authorize
	// the exact sealed binding again before any bytes leave the service.
	if err != nil {
		return ExecutionOutcome{}, err
	}
	if err := s.checkOwner(ctx, owner, sealed.Binding); err != nil {
		return ExecutionOutcome{}, err
	}
	return outcome, nil
}

func (s *ExecutionService) prepareDirect(ctx context.Context, item *managedExecution, sealed *sealedExecution) error {
	b := item.binding
	if b.Transport == "agent" && (sealed.Action == "execute_shell" || hostManagementAction(sealed.Action)) {
		var instance string
		var err error
		if sealed.Action == "execute_shell" {
			instance, err = s.hub.BackgroundExecutionInstance(b.AgentID)
		} else {
			instance, err = s.hub.ManagementExecutionInstance(b.AgentID)
		}
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			return err
		}
		if err != nil || instance != b.Instance {
			return executionFailure("execution_unsupported", "Agent 不支持此操作或原进程已变化")
		}
	}
	switch sealed.Action {
	case "read_file", "edit_file":
		plan, _, err := s.prepareHostManagement(ctx, item.direct.Actor, "", 0, item, sealed.Action, &sealed.Request, InlineSessionToolVersion, "")
		sealed.HostManagement = plan
		return err
	case "query_sql":
		if code := dbworkspace.QuerySQLAdmissionForEngine(b.DatabaseEngine, sealed.Request.SQL); code != "" {
			return executionFailure(code, "只读查询不支持该语句")
		}
	case "execute_sql":
		if code := dbworkspace.DirectSQLAdmissionForTransport(b.DatabaseEngine, b.DatabaseJDBCDriverID, sealed.Request.SQL); code != "" {
			return executionFailure(code, "数据库连接不支持该语句，事务请使用专用工具")
		}
	}
	return nil
}
