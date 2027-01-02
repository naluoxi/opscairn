package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type ExecutionSessionContext struct {
	State            string `json:"state"`
	TransactionState string `json:"transaction_state"`
	IsolationLevel   string `json:"isolation_level"`
	ReadOnly         *bool  `json:"read_only"`
}

func unknownExecutionSessionContext() ExecutionSessionContext {
	return ExecutionSessionContext{State: "lost", TransactionState: "unknown"}
}

// GetExecutionSessionContext observes only the owned execution connection. It
// never borrows the query pool, reconnects, or ends an existing transaction.
func (s *Service) GetExecutionSessionContext(ctx context.Context, actor *auth.User, token string, id idgen.ID) (ExecutionSessionContext, error) {
	unknown := unknownExecutionSessionContext()
	if actor == nil || token == "" {
		return unknown, authz.ErrDenied
	}
	if !s.Enabled() {
		return unknown, ErrUnavailable
	}
	s.mu.Lock()
	item := s.executionSessions[id]
	s.mu.Unlock()
	if item == nil || item.connection.conversation != 0 || item.connection.direct != nil || item.actor.ID != actor.ID || item.login != secrets.Hash(token) {
		return unknown, authz.ErrNotFound
	}
	return item.observeContext(ctx, actor)
}

func (item *ExecutionSession) ConversationContext(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) (ExecutionSessionContext, error) {
	if conversation == 0 || item.connection.conversation != conversation || !item.valid(ctx, actor, token) {
		return unknownExecutionSessionContext(), authz.ErrDenied
	}
	return item.observeContext(ctx, actor)
}

func (item *ExecutionSession) DirectContext(ctx context.Context) (ExecutionSessionContext, error) {
	if item.connection.direct == nil || !item.service.Enabled() {
		return unknownExecutionSessionContext(), authz.ErrDenied
	}
	return item.observeContext(ctx, item.actor)
}

func (item *ExecutionSession) observeContext(ctx context.Context, actor *auth.User) (ExecutionSessionContext, error) {
	s, id := item.service, item.ID
	unknown := unknownExecutionSessionContext()
	valid := func() bool {
		return item.live.Load() && s.validConnection(ctx, actor, item.connection)
	}
	if !valid() {
		item.Close()
		return unknown, authz.ErrDenied
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.execution.context", fmt.Sprint(id), executionRequestAudit(ctx, actor, item.connection, "")); err != nil {
		return unknown, err
	}
	if !item.initialize.TryLock() {
		return unknown, ErrBusy
	}
	core := item.core
	item.initialize.Unlock()
	if core == nil {
		return unknown, ErrBusy
	}
	if err := s.checkGateway(ctx, item.connection); err != nil {
		return unknown, err
	}
	result, err := core.sessionContext(ctx)
	if ctx.Err() != nil {
		return unknown, ctx.Err()
	}
	if !valid() {
		item.Close()
		return unknown, authz.ErrDenied
	}
	return result, err
}

func (s *executionDatabaseSession) sessionContext(ctx context.Context) (ExecutionSessionContext, error) {
	if s.oracle != nil {
		return s.oracleSessionContext(ctx)
	}
	if s.mysql != nil {
		return s.mySQLSessionContext(ctx)
	}
	result := unknownExecutionSessionContext()
	if !s.op.TryLock() {
		return result, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() {
		return result, nil
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	wire, err := transactionWireState(s.conn)
	if err != nil {
		s.invalidate()
		return result, nil
	}
	result.State = "active"
	if wire == 'E' {
		result.TransactionState = "failed"
		return result, nil
	}
	if wire == 'I' && s.tx == nil && !s.failed {
		result.TransactionState = "idle"
	} else if wire == 'T' && s.tx != nil && !s.failed {
		result.TransactionState = "in_transaction"
	} else {
		return result, nil
	}
	var queryer interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	} = s.conn
	if s.tx != nil {
		queryer = s.tx
	}
	var isolation, readOnly string
	// SHOW reads the current GUC without taking a transaction snapshot. A SELECT
	// current_setting here would prevent a later SET TRANSACTION ISOLATION LEVEL.
	for _, query := range []struct {
		sql    string
		target *string
	}{
		{"SHOW transaction_isolation", &isolation},
		{"SHOW transaction_read_only", &readOnly},
	} {
		if err := queryer.QueryRowContext(ctx, query.sql).Scan(query.target); err != nil {
			var diagnostic *pgconn.PgError
			if errors.As(err, &diagnostic) && ctx.Err() == nil {
				state, stateErr := transactionWireState(s.conn)
				if stateErr != nil || diagnostic.Severity == "FATAL" || diagnostic.Severity == "PANIC" {
					s.invalidate()
					return unknownExecutionSessionContext(), nil
				}
				result.TransactionState = "unknown"
				if state == 'E' {
					result.TransactionState = "failed"
				}
				return result, nil
			}
			s.invalidate()
			if ctx.Err() != nil {
				return unknownExecutionSessionContext(), ctx.Err()
			}
			return unknownExecutionSessionContext(), nil
		}
	}
	after, err := transactionWireState(s.conn)
	if err != nil {
		s.invalidate()
		return unknownExecutionSessionContext(), nil
	}
	if after != wire || (readOnly != "on" && readOnly != "off") {
		result.TransactionState = "unknown"
		if after == 'E' {
			result.TransactionState = "failed"
		}
		return result, nil
	}
	result.IsolationLevel = isolation
	value := readOnly == "on"
	result.ReadOnly = &value
	return result, nil
}
