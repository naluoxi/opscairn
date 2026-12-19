package dbworkspace

import (
	"context"
	"errors"
	"math/big"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func mysqlPlainBegin(node ast.StmtNode) bool {
	begin, ok := node.(*ast.BeginStmt)
	return ok && begin.Mode == "" && !begin.ReadOnly && !begin.CausalConsistencyOnly && begin.AsOf == nil
}

func (item *transactionSession) beginMySQLTransaction(ctx context.Context) error {
	// Native manual mode persists across DDL's implicit commits. A Go sql.Tx
	// would still exist after such a commit while later DML auto-commits.
	if item.jdbc != nil {
		// Fix the same parser/session defaults as the native connector before
		// enabling manual mode. JDBC setAutoCommit(false) sends SET, not START.
		if _, err := item.jdbc.Execute(ctx, "SET SESSION sql_mode='STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION',completion_type=0,autocommit=1", nil, jdbcworker.Limits{}); err != nil {
			return err
		}
		if _, err := item.jdbc.Begin(ctx); err != nil {
			return err
		}
	} else if _, err := item.conn.ExecContext(ctx, "SET autocommit=0"); err != nil {
		return err
	}
	state, err := item.mysqlSettings(ctx)
	if err != nil {
		return err
	}
	if state.Automatic {
		return ErrConflict
	}
	item.mu.Lock()
	item.view.NativeState = state.NativeState
	if item.view.NativeState == "" {
		item.view.NativeState = "unknown"
	}
	item.view.SQLSequence = "0"
	item.view.AffectedKnown = false
	item.mu.Unlock()
	return nil
}

func (item *transactionSession) endMySQLTransaction(ctx context.Context, commit bool) error {
	command := "ROLLBACK"
	if commit {
		command = "COMMIT"
	}
	if item.jdbc != nil {
		if err := item.closeNativeCursors(ctx); err != nil {
			return err
		}
		// Execute the original end command once even for an idle transaction;
		// JDBC commit/rollback may optimize it away based on driver state.
		if _, err := item.jdbc.Execute(ctx, command, nil, jdbcworker.Limits{}); err != nil {
			return err
		}
	} else if _, err := item.conn.ExecContext(ctx, command); err != nil {
		return err
	}
	state, err := item.mysqlSettings(ctx)
	if err != nil {
		return err
	}
	if state.Automatic {
		return ErrConflict
	}
	return nil
}

func (s *Service) executeMySQLInTransaction(ctx context.Context, item *transactionSession, execution idgen.ID, payload preparedSQL, result *Result, count *int) string {
	if item.jdbc != nil && item.hasJDBCCursor() {
		result.Message = "请先关闭原结果游标。本条 SQL 未执行，事务未结束。"
		return "expired"
	}
	parts, err := mysqlStatements(payload.SQL)
	if err != nil {
		return "expired"
	}
	for _, part := range parts {
		if mysqlControl(part) && !(len(parts) == 1 && mysqlPlainBegin(part)) {
			return "expired"
		}
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var sets []Result
	truncated := false
	for index, node := range parts {
		*count = *count + 1
		var part Result
		var runErr error
		var state mysqlObservedSettings
		var stateErr error
		// Earlier SELECTs must finish before the next statement uses this
		// streaming connection. Their later reads are new confirmed queries.
		if item.jdbc != nil && mysqlSelect(node) && (index < len(parts)-1 || payload.ResultRead != nil) {
			limit, offset := 100, idgen.Long(0)
			if payload.ResultRead != nil {
				limit, offset = payload.ResultRead.Limit, payload.ResultRead.Offset
			}
			started := time.Now()
			var native jdbcworker.Result
			part, native, runErr = mysqlJDBCWindow(ctx, item.jdbc, item.connection.Engine, item.connection.Database, node, offset, limit, &budget)
			if native.Known && !native.Dispatched && (native.Code == "jdbc_not_dispatched" || native.Code == "jdbc_cancelled_not_dispatched" || native.Code == "jdbc_busy") {
				*count = *count - 1
				result.Message = manualStatementNotDispatched(native.Code)
				return "expired"
			}
			part.StatementSQL, part.StatementLabel, part.StatementCount, part.Affected = node.OriginalText(), "SELECT", 1, 0
			part.StartedAt, part.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
			part.ElapsedMS = int(time.Since(started).Milliseconds())
			part.RereadAvailable = runErr == nil && len(part.Columns) > 0
			// The original manual RW session has no native READ ONLY proof.
			// Even a syntactically plain view can have indirect write effects.
			part.RereadRequiresConfirmation = part.RereadAvailable
			part.Reexecuted = payload.ResultRead != nil
			if payload.ResultRead != nil {
				part.CursorPage = payload.ResultRead.Page
			}
			if runErr != nil {
				part.Rows = nil
				part.CanFetchMore = false
				mysqlError(&part, runErr)
			}
			state, stateErr = item.mysqlSettings(ctx)
		} else if item.jdbc != nil && mysqlSelect(node) {
			if ctx.Err() != nil {
				*count = *count - 1
				result.Message = manualStatementNotDispatched("jdbc_cancelled_not_dispatched")
				return "expired"
			}
			state, stateErr = item.mysqlSettings(ctx)
			if stateErr != nil || state.Automatic {
				*count = *count - 1
				s.closeTransaction(item, "unknown", "unknown", "SQL 未发送，请核对原会话状态。")
				return "unknown"
			}
			limits := jdbcworker.Limits{Rows: min(100, budget.rows), CellBytes: MaxCellBytes, ResultBytes: max(1024, budget.bytes)}
			if budget.bytes < 32*1024 {
				limits.Rows = 0
			}
			started := time.Now()
			var native jdbcworker.Result
			comments, lookupErr := mysqlJDBCComments(ctx, item.jdbc, item.connection.Engine, item.connection.Database, node)
			if lookupErr != nil {
				*count = *count - 1
				var failure *jdbcworker.Failure
				if errors.As(lookupErr, &failure) && failure.Result.Known && !failure.Result.Dispatched {
					result.Message = manualStatementNotDispatched(failure.Result.Code)
					return "expired"
				}
				runErr = lookupErr
				mysqlError(&part, runErr)
				part.StatementSQL, part.StatementLabel = node.OriginalText(), "SELECT"
				part.Message = "字段描述读取失败，本条 SQL 未执行。"
			} else {
				var err error
				native, err = item.jdbc.ExecutePaged(ctx, node.OriginalText(), nil, limits)
				part, runErr = nativeSelectResult(native, item.connection.Engine, node.OriginalText(), &budget, err)
				if runErr == nil {
					attachResultColumnComments(&part, mysqlResultComments(node, native.Columns, comments), &budget)
				}
			}
			part.StartedAt, part.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
			part.ElapsedMS = int(time.Since(started).Milliseconds())
			part.StatementIndex, part.CursorPage = index+1, idgen.Long(native.CursorPage)
			if native.Known && !native.Dispatched && (native.Code == "jdbc_busy" || native.Code == "jdbc_cancelled_not_dispatched" || native.Code == "jdbc_not_dispatched") {
				*count = *count - 1
				result.Message = manualStatementNotDispatched(native.Code)
				return "expired"
			}
			if runErr == nil && native.Cursor != 0 {
				s.retainSelectCursor(item, execution, payload, native, &part)
				// An unfinished streaming result may precede the server's final
				// status packet. Do not display the preceding command's IN_TRANS.
				state.Automatic, state.NativeState = !native.Manual, "unknown"
			} else {
				state, stateErr = item.mysqlSettings(ctx)
			}
		} else if item.jdbc != nil {
			part, runErr = mysqlJDBCResult(ctx, item.jdbc, node, &budget)
			state, stateErr = item.mysqlSettings(ctx)
		} else {
			part, runErr = mysqlResult(ctx, item.conn, node, &budget)
			state, stateErr = item.mysqlSettings(ctx)
		}
		part.StatementIndex = index + 1
		part.TransactionID = item.view.ID
		if mysqlPlainBegin(node) {
			part.CommandTag, part.StatementLabel = "BEGIN", "BEGIN"
		}
		var nativeError *mysql.MySQLError
		knownError := errors.As(runErr, &nativeError)
		var jdbcError *jdbcworker.Failure
		knownError = knownError || errors.As(runErr, &jdbcError) && jdbcError.Result.Known && jdbcError.Result.Code == "jdbc_sql_error" && jdbcError.Result.VendorCode > 0
		part.ServerVersion = state.ServerVersion
		if stateErr != nil || state.Automatic || runErr != nil && !knownError {
			part.TransactionState = "unknown"
			sets = append(sets, part)
			*result = part
			result.ResultSets = sets
			s.closeTransaction(item, "unknown", "unknown", "后续语句未执行，请核对原会话状态。")
			return "unknown"
		}
		part.TransactionState = state.NativeState
		if part.TransactionState == "" {
			part.TransactionState = "unknown"
		}
		item.mu.Lock()
		item.view.NativeState = part.TransactionState
		item.view.Revision++
		item.view.SQLSequence = mysqlNextSequence(item.view.SQLSequence, node, runErr)
		total, _ := new(big.Int).SetString(item.view.UpdatedRows, 10)
		added, _ := new(big.Int).SetString(reportedUpdatedRows(part), 10)
		total.Add(total, added)
		item.view.UpdatedRows = total.String()
		// Native ACTIVE does not prove transactional tables or reversible
		// effects. Without pinned object facts this is never a pending-change
		// ledger, including successful MyISAM DML and non-DDL implicit commits.
		item.view.AffectedKnown = false
		item.mu.Unlock()
		truncated = truncated || part.Truncated
		sets = append(sets, part)
		*result = part
		result.ResultSets, result.Truncated = append([]Result(nil), sets...), truncated
		if runErr != nil {
			return "unknown"
		}
	}
	return "succeeded"
}

// This is a client count of completed ordinary statements in the current
// segment, not a pending-write count or an observation of server transaction
// state. Schema/admin boundaries reset it even when the dispatched DDL fails.
func mysqlNextSequence(current string, node ast.StmtNode, runErr error) string {
	if mysqlSequenceBoundary(node) || mysqlPlainBegin(node) && runErr == nil {
		return "0"
	}
	if runErr != nil {
		return current
	}
	count, _ := strconv.ParseUint(current, 10, 64)
	return strconv.FormatUint(count+1, 10)
}

func mysqlSequenceBoundary(node ast.StmtNode) bool {
	switch node.(type) {
	case *ast.CreateDatabaseStmt, *ast.AlterDatabaseStmt, *ast.DropDatabaseStmt,
		*ast.CreateTableStmt, *ast.AlterTableStmt, *ast.DropTableStmt, *ast.TruncateTableStmt,
		*ast.CreateIndexStmt, *ast.DropIndexStmt, *ast.RenameTableStmt, *ast.CreateViewStmt,
		*ast.LockTablesStmt, *ast.UnlockTablesStmt, *ast.AnalyzeTableStmt,
		*ast.OptimizeTableStmt, *ast.RepairTableStmt, *ast.FlushStmt,
		*ast.CreateUserStmt, *ast.AlterUserStmt, *ast.DropUserStmt, *ast.RenameUserStmt,
		*ast.GrantStmt, *ast.RevokeStmt, *ast.SetPwdStmt:
		return true
	}
	return false
}
