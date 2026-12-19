package dbworkspace

import (
	"context"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func mysqlSelect(node ast.StmtNode) bool {
	switch node.(type) {
	case *ast.SelectStmt, *ast.SetOprStmt:
		return true
	}
	return false
}

// Use the existing dialect parsers. A row-producing DML, EXPLAIN or procedure
// is not made eligible just because the driver returned column metadata.
func jdbcSelectSQL(engine, statement string) bool {
	if isMySQL(engine) {
		parts, err := mysqlStatements(statement)
		return err == nil && len(parts) == 1 && mysqlSelect(parts[0])
	}
	if engine == "oracle" {
		parts, err := oracleStatements(statement)
		return err == nil && len(parts) == 1 && parts[0].Query && !parts[0].Denied
	}
	return false
}

// Earlier statements in the same transaction may already have run.
func manualStatementNotDispatched(code string) string {
	switch code {
	case "jdbc_cancelled_not_dispatched":
		return "本条 SQL 已在执行前取消，事务未结束。"
	case "jdbc_busy":
		return "数据库正忙，本条 SQL 未执行，事务未结束。"
	default:
		return "本条 SQL 未执行，事务未结束。"
	}
}

func nativeSelectResult(native jdbcworker.Result, engine, statement string, budget *resultBudget, runErr error) (Result, error) {
	part, err := collectJDBC(native, budget)
	if runErr != nil {
		err = runErr
	}
	part.StatementSQL, part.StatementLabel = statement, "SELECT"
	part.StatementCount, part.Affected = 1, 0
	part.Paged = true
	if err == nil {
		attachInsertTarget(&part, engine, statement, native.Columns, budget)
	}
	if isMySQL(engine) {
		part.TransactionState = mysqlJDBCTransactionState(native.TransactionState)
		if err != nil {
			mysqlError(&part, err)
		}
	} else if err != nil {
		jdbcOracleError(&part, err)
	}
	return part, err
}

func (s *Service) retainSelectCursor(item *transactionSession, execution idgen.ID, payload preparedSQL, native jdbcworker.Result, part *Result) {
	if native.Cursor == 0 {
		return
	}
	timeout := QueryTimeout
	if payload.TimeoutMS > 0 {
		timeout = time.Duration(payload.TimeoutMS) * time.Millisecond
	}
	cursor := &jdbcResultCursor{id: s.ids.NewID(), execution: execution, worker: native.Cursor,
		page: native.CursorPage, statement: part.StatementSQL, index: part.StatementIndex, timeout: timeout}
	if isMySQL(item.connection.Engine) || item.connection.Engine == "oracle" {
		cursor.columnComments = append([]string(nil), part.ColumnComments...)
	}
	item.mu.Lock()
	if item.cursors == nil {
		item.cursors = make(map[idgen.ID]*jdbcResultCursor)
	}
	for id, old := range item.cursors {
		if old.worker == 0 {
			delete(item.cursors, id)
		}
	}
	item.cursors[cursor.id] = cursor
	item.mu.Unlock()
	part.CursorID, part.CursorExecutionID, part.CursorPage = cursor.id, execution, idgen.Long(cursor.page)
	part.CanFetchMore = true
}

func (item *transactionSession) hasJDBCCursor() bool {
	item.mu.Lock()
	defer item.mu.Unlock()
	for _, cursor := range item.cursors {
		if cursor.worker != 0 {
			return true
		}
	}
	return false
}

func (item *transactionSession) closeNativeCursors(ctx context.Context) error {
	if item.jdbc == nil || !item.hasJDBCCursor() {
		return nil
	}
	if err := item.jdbc.CloseCursor(ctx, 0); err != nil {
		return err
	}
	item.mu.Lock()
	item.cursors, item.lastCursorPage = nil, nil
	item.mu.Unlock()
	return nil
}
