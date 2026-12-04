package dbworkspace

import (
	"context"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// Read one bounded window of this new execution. Skipped rows are discarded
// from bounded protocol frames, not cached. Fetch never executes the SQL again.
func postgresJDBCWindow(ctx context.Context, session *jdbcworker.Session, statement string, offset idgen.Long, limit int, budget *resultBudget) (result Result, reply jdbcworker.Result, err error) {
	return jdbcResultWindow(ctx, session, "postgres", statement, offset, limit, budget)
}

func jdbcResultWindow(ctx context.Context, session *jdbcworker.Session, engine, statement string, offset idgen.Long, limit int, budget *resultBudget) (result Result, reply jdbcworker.Result, err error) {
	collect := func(native jdbcworker.Result) (Result, error) {
		if engine == "postgres" {
			return postgresJDBCResult(native, statement, budget)
		}
		return collectJDBC(native, budget)
	}
	if offset < 0 || limit < 1 || limit > MaxRows {
		return result, jdbcworker.Result{Code: "jdbc_not_dispatched", Known: true}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return result, jdbcworker.Result{Code: "jdbc_not_dispatched", Known: true}, err
	}
	firstRows := min(100, limit)
	if offset > 0 {
		firstRows = int(min(idgen.Long(100), offset))
	}
	native, err := session.ExecutePaged(ctx, statement, nil, jdbcworker.Limits{Rows: firstRows, CellBytes: MaxCellBytes, ResultBytes: MaxBytes})
	dispatched, cursor := native.Dispatched, native.Cursor
	lastState := native.TransactionState
	remaining := int64(offset)
	more := false
	for {
		dispatched = dispatched || native.Dispatched
		if native.Cursor != 0 || native.Known && native.Code == "ok" {
			cursor = native.Cursor
		}
		if native.TransactionState != "" {
			lastState = native.TransactionState
		}
		if err != nil {
			result, _ = collect(native)
			break
		}
		skip := min(remaining, int64(len(native.Rows)))
		native.Rows = native.Rows[skip:]
		remaining -= skip
		if remaining == 0 {
			wanted := min(limit-len(result.Rows), budget.rows)
			more = len(native.Rows) > wanted || native.Cursor != 0 || native.MoreRows
			frame := native
			if len(frame.Rows) > wanted {
				frame.Rows = frame.Rows[:wanted]
			}
			part, collectErr := collect(frame)
			omitted := len(part.Rows) < len(frame.Rows) || len(part.Columns) < len(frame.Columns)
			more = more || omitted
			if result.Columns == nil {
				result = part
			} else {
				result.Rows = append(result.Rows, part.Rows...)
				result.Truncated = result.Truncated || part.Truncated
			}
			if collectErr != nil {
				err = collectErr
				break
			}
			if omitted || len(result.Rows) >= limit || budget.rows <= 0 || budget.bytes < 32*1024 {
				break
			}
		}
		if native.Cursor == 0 {
			break
		}
		if err = ctx.Err(); err != nil {
			break
		}
		native, err = session.Fetch(ctx, native.Cursor, native.CursorPage)
	}
	if result.Columns == nil && err == nil {
		// The fresh execution can now return fewer rows than the preceding one.
		native.Rows = nil
		result, err = collect(native)
	}
	if cursor != 0 {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		closeErr := session.CloseCursor(cleanup, cursor)
		cancel()
		if closeErr != nil {
			native.Known, lastState = false, ""
			err = closeErr
		}
	}
	if err != nil && dispatched && native.Known && !native.Dispatched && (native.Code == "jdbc_not_dispatched" || native.Code == "jdbc_cancelled_not_dispatched") {
		// SQL was already dispatched, but this later fetch never started. The
		// acknowledged cursor close does not end the original transaction.
		native.Code = "jdbc_result_read_cancelled"
	}
	if err == nil && ctx.Err() != nil && native.Known && lastState == "OPEN" {
		native.Code, err = "jdbc_result_read_cancelled", ctx.Err()
	}
	if err == nil && engine == "postgres" && len(native.Columns) > 0 {
		lastState = addJDBCColumnComments(ctx, session, native.Columns, &result, budget)
	}
	if err == nil {
		attachInsertTarget(&result, engine, statement, native.Columns, budget)
	}
	result.ReadOffset, result.ReadLimit = offset, limit
	result.Paged, result.CanFetchMore = true, more
	result.CursorPage = offset/100 + 1
	if limit == MaxRows && more {
		result.Truncated = true
	}
	native.TransactionState, native.Dispatched = lastState, dispatched
	return result, native, err
}

func postgresAutomaticOutsideTransaction(statement string) bool {
	roots, err := aiSQLRoots(statement)
	if err != nil || len(roots) != 1 {
		return false
	}
	for _, name := range []string{"VacuumStmt", "CreatedbStmt", "DropdbStmt", "CreateTableSpaceStmt", "DropTableSpaceStmt", "AlterSystemStmt"} {
		if roots[0][name] != nil {
			return true
		}
	}
	return false
}

func (s *Service) executePostgresJDBCAutomatic(ctx context.Context, c Connection, execution idgen.ID, payload preparedSQL, result *Result, count *int) string {
	parts := batchStatements(payload.SQL)
	if len(parts) == 0 || len(parts) > MaxReadStatements || transactionControlSQL(payload.SQL) {
		result.ErrorCode, result.ErrorSeverity = "sql_plan_unsupported", "ERROR"
		result.ErrorMessage = "此 SQL 无法按当前语法安全拆分，或包含应由事务工具处理的控制语句；SQL 未执行。"
		return "expired"
	}
	// Cancellation targets the active JDBC request first. Keep its authorized
	// transport alive through the bounded native acknowledgement and Close.
	lifetime, stop := context.WithCancel(context.Background())
	defer stop()
	session, err := s.openJDBCManual(ctx, lifetime, c)
	if err != nil {
		result.Message = "连接准备失败，SQL 未派发。"
		return "expired"
	}
	defer s.closeJDBCAutomatic(c, execution, session)
	outside := len(parts) == 1 && postgresAutomaticOutsideTransaction(parts[0])
	if !outside {
		if _, err = session.Begin(ctx); err != nil {
			return "unknown"
		}
		if payload.ReadOnly {
			if _, err = session.Execute(ctx, "SET TRANSACTION READ ONLY", nil, jdbcworker.Limits{}); err != nil {
				return "unknown"
			}
		}
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var sets []Result
	for index, statement := range parts {
		if !s.valid(ctx, c.actor, c.ID, c.Version, c.sessionHash, true) {
			return "unknown"
		}
		started := time.Now()
		*count = *count + 1
		limit, offset := 100, idgen.Long(0)
		if payload.ResultRead != nil {
			limit, offset = payload.ResultRead.Limit, payload.ResultRead.Offset
		}
		var part Result
		var state string
		if outside {
			native, runErr := session.Execute(ctx, statement, nil, jdbcworker.Limits{})
			part, err = postgresJDBCResult(native, statement, &budget)
			if runErr != nil {
				err = runErr
			}
			state = native.TransactionState
		} else {
			var native jdbcworker.Result
			part, native, err = postgresJDBCWindow(ctx, session, statement, offset, limit, &budget)
			state = native.TransactionState
		}
		part.StatementIndex = index + 1
		part.StartedAt, part.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
		part.ElapsedMS = int(time.Since(started).Milliseconds())
		part.Returning, _ = postgresReturning(statement)
		part.Reexecuted = payload.ResultRead != nil
		if payload.ResultRead != nil {
			part.CursorPage = payload.ResultRead.Page
		}
		part.RereadAvailable = !outside && len(part.Columns) > 0
		part.RereadRequiresConfirmation = part.RereadAvailable && !readOnlySQL(statement)
		sets = append(sets, part)
		*result = part
		result.ResultSets = append([]Result(nil), sets...)
		if err != nil || state != "OPEN" && !(outside && state == "IDLE") {
			result.Rows = nil
			for i := range result.ResultSets {
				result.ResultSets[i].Rows = nil
				result.ResultSets[i].RereadAvailable = false
			}
			result.RereadAvailable = false
			var native *jdbcworker.Failure
			known := errors.As(err, &native) && native.Result.Known && native.Result.Code == "jdbc_sql_error"
			result.TransactionState = "unknown"
			if known && !outside {
				cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				ack, rollbackErr := session.Rollback(cleanup)
				cancel()
				if rollbackErr == nil && ack.Known && ack.TransactionState == "IDLE" {
					result.TransactionState = "rolled_back"
				}
			}
			return "unknown"
		}
	}
	if !outside {
		if !s.valid(ctx, c.actor, c.ID, c.Version, c.sessionHash, true) {
			result.Rows, result.ResultSets = nil, nil
			result.RereadAvailable, result.CanFetchMore = false, false
			result.TransactionState = "unknown"
			return "unknown"
		}
		ack, err := session.Commit(ctx)
		if err != nil || !ack.Known || ack.TransactionState != "IDLE" || ack.Manual {
			// A prefix is not a committed result. Never offer a reexecution from
			// this uncertain commit or publish its rows as successful output.
			result.Rows, result.ResultSets = nil, nil
			result.RereadAvailable, result.CanFetchMore = false, false
			result.TransactionState = "unknown"
			return "unknown"
		}
	}
	result.TransactionState = "committed"
	for i := range result.ResultSets {
		result.ResultSets[i].TransactionState = "committed"
	}
	return "succeeded"
}
