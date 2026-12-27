package dbworkspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// cursorOwner only finds the original transaction. An execution/cursor ID is
// never authority to borrow a connection or run the saved SQL again.
func (s *Service) cursorOwner(ctx context.Context, actor *auth.User, token string, execution, cursor idgen.ID) (*transactionSession, *jdbcResultCursor, error) {
	status, err := s.Status(ctx, actor, token, execution)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.transactions {
		if item.actor.ID != actor.ID || item.sessionHash != secrets.Hash(token) || item.connection.ID != status.ConnectionID {
			continue
		}
		item.mu.Lock()
		candidate := item.cursors[cursor]
		item.mu.Unlock()
		if candidate != nil && candidate.execution == execution {
			return item, candidate, nil
		}
	}
	return nil, nil, authz.ErrNotFound
}

func (s *Service) FetchCursor(ctx context.Context, actor *auth.User, token string, execution, cursor idgen.ID, page idgen.Long) (Result, error) {
	if page < 0 {
		return Result{}, ErrInvalid
	}
	item, owned, err := s.cursorOwner(ctx, actor, token, execution, cursor)
	if err != nil {
		return Result{}, err
	}
	if !item.op.TryLock() {
		return Result{}, ErrBusy
	}
	defer item.op.Unlock()
	if item.checkExecution(item.connection) != nil || !s.valid(ctx, actor, item.connection.ID, item.connection.Version, item.sessionHash, true) {
		return Result{}, ErrConflict
	}
	if cached := item.lastCursorPage; cached != nil && cached.cursor == cursor && cached.expected >= uint64(page) {
		return cached.result, nil
	}
	item.mu.Lock()
	active := item.view.State == "active"
	item.mu.Unlock()
	if !active || owned.worker == 0 || owned.page != uint64(page) {
		return Result{}, ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, owned.timeout)
	defer cancel()
	stop := context.AfterFunc(item.ctx, cancel)
	defer stop()
	s.mu.Lock()
	if _, running := s.active[execution]; running {
		s.mu.Unlock()
		return Result{}, ErrBusy
	}
	s.active[execution] = running{user: actor.ID, cancel: cancel, transaction: item.view.ID}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.active, execution)
		s.mu.Unlock()
	}()
	detail := executionAudit(actor, item.connection, "requested", execution, item.view.ID)
	detail.OperationID = auth.NewAuditOperation("fetch")
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.result.fetch_requested", fmt.Sprint(cursor), detail); err != nil {
		return Result{}, err
	}
	if !s.valid(ctx, actor, item.connection.ID, item.connection.Version, item.sessionHash, true) {
		return Result{}, authz.ErrDenied
	}
	if err := s.checkGateway(ctx, item.connection); err != nil {
		return Result{}, err
	}
	started := time.Now()
	// Consume the expected page before dispatch. A cancelled/lost fetch never
	// makes this old position eligible for another driver call.
	owned.page++
	native, runErr := item.jdbc.Fetch(ctx, owned.worker, uint64(page))
	budget := resultBudget{rows: 100, bytes: MaxBytes}
	var result Result
	var collectErr error
	if item.connection.Engine == "postgres" {
		result, collectErr = postgresJDBCResult(native, owned.statement, &budget)
	} else {
		result, collectErr = nativeSelectResult(native, item.connection.Engine, owned.statement, &budget, runErr)
	}
	if runErr == nil {
		runErr = collectErr
	}
	if item.connection.Engine == "postgres" && runErr == nil && len(native.Columns) > 0 {
		attachInsertTarget(&result, "postgres", owned.statement, native.Columns, &budget)
		native.TransactionState = addJDBCColumnComments(ctx, item.jdbc, native.Columns, &result, &budget)
	}
	if (isMySQL(item.connection.Engine) || item.connection.Engine == "oracle") && runErr == nil {
		attachResultColumnComments(&result, owned.columnComments, &budget)
	}
	result.StatementIndex, result.StatementCount, result.TransactionID = owned.index, 0, item.view.ID
	result.CursorPage = idgen.Long(native.CursorPage)
	result.StartedAt, result.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
	result.ElapsedMS = int(time.Since(started).Milliseconds())
	var failure *jdbcworker.Failure
	known := errors.As(runErr, &failure) && failure.Result.Known && failure.Result.Code == "jdbc_sql_error"
	stateKnown := native.Known && native.Manual
	if item.connection.Engine == "postgres" {
		stateKnown = native.TransactionState == "OPEN" || native.TransactionState == "FAILED"
	}
	if ctx.Err() != nil || runErr != nil && !known || !stateKnown {
		owned.worker = 0
		s.closeTransaction(item, "unknown", "unknown", "读取中断，请核对事务状态。")
		return Result{}, ErrRemote
	}
	if !s.valid(ctx, actor, item.connection.ID, item.connection.Version, item.sessionHash, true) {
		s.closeTransaction(item, "unknown", "unknown", "原数据库访问已失效。")
		return Result{}, authz.ErrDenied
	}
	owned.worker, owned.page = native.Cursor, native.CursorPage
	item.mu.Lock()
	item.view.Revision++
	if isMySQL(item.connection.Engine) {
		item.view.NativeState = mysqlJDBCTransactionState(native.TransactionState)
		if native.Cursor != 0 {
			item.view.NativeState = "unknown"
			result.TransactionState = "unknown"
		}
	}
	if item.connection.Engine == "postgres" && (native.TransactionState == "FAILED" || runErr != nil) {
		item.view.State, item.view.AffectedKnown = "failed", false
		result.TransactionState = "failed"
		owned.worker = 0
	}
	item.mu.Unlock()
	result.CursorID, result.CursorExecutionID = cursor, execution
	result.CanFetchMore = owned.worker != 0
	detail.Outcome = "succeeded"
	if runErr != nil {
		detail.Outcome = "failed"
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.result.fetch", fmt.Sprint(cursor), detail); err != nil {
		s.closeTransaction(item, "unknown", "unknown", "读取结果时审计记录写入失败。")
		return Result{}, err
	}
	if runErr == nil {
		item.mu.Lock()
		s.attachGrid(&result, item.connection, execution, item.view.ID, item.view.Revision, item.epoch)
		item.mu.Unlock()
	}
	item.lastCursorPage = &jdbcCursorPage{cursor: cursor, expected: uint64(page), result: result}
	return result, nil
}

func (s *Service) CloseCursor(ctx context.Context, actor *auth.User, token string, execution, cursor idgen.ID) error {
	item, owned, err := s.cursorOwner(ctx, actor, token, execution, cursor)
	if err != nil {
		if errors.Is(err, authz.ErrNotFound) {
			// Closing an already retired cursor is idempotent, but the saved
			// execution must still belong to this exact authorized login.
			if _, statusErr := s.Status(ctx, actor, token, execution); statusErr == nil {
				return nil
			}
		}
		return err
	}
	if !item.op.TryLock() {
		return ErrBusy
	}
	defer item.op.Unlock()
	if item.checkExecution(item.connection) != nil || !s.valid(ctx, actor, item.connection.ID, item.connection.Version, item.sessionHash, true) {
		return ErrConflict
	}
	detail := executionAudit(actor, item.connection, "requested", execution, item.view.ID)
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.result.close_requested", fmt.Sprint(cursor), detail); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(item.ctx, cancel)
	defer stop()
	if owned.worker != 0 {
		if err := item.jdbc.CloseCursor(ctx, owned.worker); err != nil {
			s.closeTransaction(item, "unknown", "unknown", "关闭游标时出错，请核对事务状态。")
			return ErrRemote
		}
		owned.worker = 0
	}
	item.mu.Lock()
	delete(item.cursors, cursor)
	// Closing a stream retires fetching. An editable displayed page stays
	// bound to its original session, revision and cache expiry.
	if item.lastCursorPage != nil && item.lastCursorPage.cursor == cursor && item.lastCursorPage.result.Grid == nil {
		item.lastCursorPage = nil
	}
	item.mu.Unlock()
	detail.Outcome = "succeeded"
	return s.audit.AuditEvent(ctx, actor.Username, "database.result.close", fmt.Sprint(cursor), detail)
}
