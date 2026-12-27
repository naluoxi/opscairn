package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const InlineSessionToolVersion = 12

func SupportsPersonalCopy(version int) bool {
	return version == PersonalCopyToolVersion || version == InlineSessionToolVersion
}

// A target explicitly requests a fresh session. An ID always selects the exact
// original session, including when that session has been lost.
func firstSessionTarget(version int, action string, raw json.RawMessage, r ExecutionRequest) (ExecutionRequest, bool, error) {
	var target ExecutionRequest
	if version != InlineSessionToolVersion {
		return target, false, nil
	}
	var canOpen bool
	switch action {
	case "execute_shell", "execute_sql", "begin_transaction", "read_file":
		canOpen = true
	case "edit_file", "get_execution_status", "get_database_session_context", "commit_transaction", "rollback_transaction", "close_execution_session":
	default:
		return target, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return target, false, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	// encoding/json also decodes case-insensitive aliases. Accepting aliases
	// here would let SESSION_ID escape the mutually exclusive target check.
	for key := range fields {
		if strings.ToLower(key) != key {
			return target, false, executionFailure("invalid_execution_arguments", "请使用工具声明的参数名")
		}
	}
	if fields["session_id"] != nil || !canOpen {
		if r.SessionID <= 0 || fields["transport"] != nil || fields["host_id"] != nil || fields["cwd"] != nil || fields["connection_id"] != nil || fields["database_id"] != nil {
			return target, false, executionFailure("invalid_execution_arguments", "请使用有效的原会话 ID，不可同时指定目标")
		}
		return target, false, nil
	}
	target = ExecutionRequest{Transport: r.Transport, HostID: r.HostID, CWD: r.CWD, ConnectionID: r.ConnectionID, DatabaseID: r.DatabaseID}
	switch action {
	case "execute_shell":
		validTransport := r.Transport == "agent" && fields["connection_id"] == nil ||
			r.Transport == "ssh" && r.ConnectionID > 0
		if !validTransport || fields["database_id"] != nil {
			return target, false, executionFailure("invalid_execution_arguments", "请指定主机、连接方式和绝对工作目录，SSH 还需选择连接")
		}
	case "read_file":
		if fields["transport"] != nil || fields["connection_id"] != nil || fields["database_id"] != nil {
			return target, false, executionFailure("invalid_execution_arguments", "首次读取请指定 Agent 主机和绝对工作目录")
		}
		target.Transport = "agent"
	default:
		if r.DatabaseID <= 0 || fields["transport"] != nil || fields["host_id"] != nil || fields["connection_id"] != nil || fields["cwd"] != nil {
			return target, false, executionFailure("invalid_execution_arguments", "首次数据库操作请指定 database_id")
		}
		target.Transport = "database"
	}
	return target, true, nil
}

func (s *ExecutionService) insertSession(ctx context.Context, tx *sql.Tx, actor *auth.User, token string, conversation idgen.ID, b executionBinding) error {
	return s.insertSessionFor(ctx, tx, panelOwner(actor, token, conversation), b)
}

func (s *ExecutionService) insertSessionFor(ctx context.Context, tx *sql.Tx, owner executionOwner, b executionBinding) error {
	binding, err := json.Marshal(b)
	if err != nil {
		return err
	}
	defer clear(binding)
	_, err = tx.ExecContext(ctx, `INSERT INTO execution_sessions
(id,user_id,session_hash,conversation_id,transport,resource_kind,resource_id,encrypted_binding,state,revision)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, b.ID, owner.actor.ID, owner.login(), owner.conversationID(),
		b.Transport, b.Resource.Kind, b.Resource.ID, s.vault.Seal("execution-session:"+fmt.Sprint(b.ID), binding), b.State, b.Revision)
	return err
}

// Opening the idle transport establishes the real CWD/physical connection for
// review. It never dispatches the proposed command or SQL. Persist its binding
// and audit first; the subsequent operation uses its own approval and receipt.
func (s *ExecutionService) openFirstSession(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, item *managedExecution, action string, mode Mode, version idgen.Long) error {
	if err := s.resource(ctx, actor, token, item.binding); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	boundMode, boundVersion, err := executionToolPolicy(ctx, tx, actor.ID, conversation, tool, true)
	if err != nil || boundMode != mode || boundVersion != version {
		return ErrExecution
	}
	if err := checkUnresolvedResource(ctx, tx, conversation, action, item.binding.Resource, 0); err != nil {
		return err
	}
	if err := s.insertSession(ctx, tx, actor, token, conversation, item.binding); err != nil {
		return err
	}
	detail := bindingAudit(auth.UserAudit(actor.ID, "requested", fmt.Sprint(tool)), item.binding)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.session.opening", fmt.Sprint(item.binding.ID), detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.openTransport(ctx, actor, token, item, mode)
}

func (s *ExecutionService) openTransport(ctx context.Context, actor *auth.User, token string, item *managedExecution, mode Mode) error {
	_, _, err := s.dispatch(ctx, actor, token, item, "open_execution_session", ExecutionRequest{}, nil, mode, 0)
	if err != nil || item.binding.State != "active" {
		// Even a lost open acknowledgement can have left an idle Agent session.
		item.binding.State = "lost"
		if err != nil {
			return err
		}
		return executionFailure("execution_session_lost", "执行会话未能建立")
	}
	item.binding.Revision++
	return s.saveSession(ctx, item)
}

func (s *ExecutionService) discardFirstSession(item *managedExecution) {
	if item.binding.State == "opening" {
		s.discardOpening(item)
		return
	}
	s.retire(item, "first_operation_not_started")
}
