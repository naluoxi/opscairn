package dbworkspace

import (
	"context"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

type jdbcResultCursor struct {
	id             idgen.ID
	execution      idgen.ID
	worker         uint64
	page           uint64
	statement      string
	index          int
	timeout        time.Duration
	columnComments []string
}

type jdbcCursorPage struct {
	cursor   idgen.ID
	expected uint64
	result   Result
}

func (item *transactionSession) endPostgresJDBCTransaction(ctx context.Context, commit bool) error {
	var result jdbcworker.Result
	var err error
	if commit {
		result, err = item.jdbc.Commit(ctx)
	} else {
		result, err = item.jdbc.Rollback(ctx)
	}
	if err == nil && result.TransactionState != "IDLE" {
		return jdbcworker.ErrLost
	}
	if err == nil {
		item.mu.Lock()
		item.cursors, item.lastCursorPage = nil, nil
		item.mu.Unlock()
	}
	return err
}

func postgresJDBCResult(native jdbcworker.Result, statement string, budget *resultBudget) (Result, error) {
	result, err := collectJDBC(native, budget)
	result.Paged = true
	result.StatementSQL, result.StatementLabel = statement, statementLabel(statement)
	result.StatementCount = 1
	result.UpdateCountReported = native.Affected >= 0
	if native.Code == "jdbc_sql_error" {
		result.ErrorCode = native.SQLState
		result.ErrorSeverity = native.Severity
		result.ErrorDetail, result.ErrorHint = native.Detail, native.Hint
		result.ErrorPosition = int(native.Position)
	}
	switch native.TransactionState {
	case "OPEN":
		result.TransactionState = "active"
	case "FAILED":
		result.TransactionState = "failed"
	default:
		result.TransactionState = "unknown"
	}
	return result, err
}

// These names come from the driver's native source metadata, never from the
// display alias or by guessing a table from the user's SQL.
func addJDBCColumnComments(ctx context.Context, session *jdbcworker.Session, columns []jdbcworker.Column, result *Result, budget *resultBudget) string {
	state := "OPEN"
	result.ColumnComments = make([]string, len(columns))
	for offset := 0; offset < len(columns); offset += 20 {
		var values []string
		var parameters []jdbcworker.Parameter
		for index := offset; index < len(columns) && index < offset+20; index++ {
			column := columns[index]
			if column.SourceSchema == "" || column.SourceTable == "" || column.SourceColumn == "" {
				continue
			}
			values = append(values, "("+strconv.Itoa(index)+",?::text,?::text,?::text)")
			for _, value := range []string{column.SourceSchema, column.SourceTable, column.SourceColumn} {
				parameters = append(parameters, jdbcworker.Parameter{Kind: jdbcworker.Text, Data: []byte(value)})
			}
		}
		if len(values) == 0 {
			continue
		}
		query := `SELECT source.column_index::text,pg_catalog.col_description(a.attrelid,a.attnum)
			FROM (VALUES ` + strings.Join(values, ",") + `) source(column_index,schema_name,table_name,column_name)
			JOIN pg_catalog.pg_namespace n ON n.nspname=source.schema_name
			JOIN pg_catalog.pg_class c ON c.relnamespace=n.oid AND c.relname=source.table_name
			JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname=source.column_name AND NOT a.attisdropped`
		native, err := session.Execute(ctx, query, parameters, jdbcworker.Limits{})
		state = native.TransactionState
		if err != nil {
			return state
		}
		commentBudget := resultBudget{rows: MaxRows, bytes: budget.bytes}
		comments, err := collectJDBC(native, &commentBudget)
		budget.bytes = commentBudget.bytes
		if err != nil {
			return state
		}
		result.Truncated = result.Truncated || comments.Truncated
		for _, row := range comments.Rows {
			if len(row) != 2 || row[0] == nil || row[1] == nil {
				continue
			}
			index, err := strconv.Atoi(*row[0])
			if err == nil && index >= 0 && index < len(result.ColumnComments) {
				result.ColumnComments[index] = *row[1]
			}
		}
	}
	return state
}

func (s *Service) executePostgresJDBCInTransaction(ctx context.Context, item *transactionSession, execution idgen.ID, payload preparedSQL, result *Result, count *int) string {
	item.mu.Lock()
	if item.cursors == nil {
		item.cursors = make(map[idgen.ID]*jdbcResultCursor)
	}
	item.mu.Unlock()
	statements := batchStatements(payload.SQL)
	if len(statements) == 0 {
		statements = []string{payload.SQL}
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var sets []Result
	for index, statement := range statements {
		started := time.Now()
		*count = *count + 1
		returning, _ := postgresReturning(statement)
		window := returning || payload.ResultRead != nil
		limits := jdbcworker.Limits{Rows: min(100, budget.rows), CellBytes: MaxCellBytes, ResultBytes: max(1024, budget.bytes)}
		if budget.bytes < 32*1024 {
			limits.Rows = 0
		}
		var native jdbcworker.Result
		var part Result
		var runErr error
		if window {
			limit, offset := 100, idgen.Long(0)
			if payload.ResultRead != nil {
				limit, offset = payload.ResultRead.Limit, payload.ResultRead.Offset
			}
			part, native, runErr = postgresJDBCWindow(ctx, item.jdbc, statement, offset, limit, &budget)
			part.Returning, part.RereadAvailable = returning, runErr == nil && len(part.Columns) > 0
			part.RereadRequiresConfirmation = part.RereadAvailable && !readOnlySQL(statement)
			part.Reexecuted = payload.ResultRead != nil
			if payload.ResultRead != nil {
				part.CursorPage = payload.ResultRead.Page
			}
			part.TransactionID = item.view.ID
		} else {
			native, runErr = item.jdbc.ExecutePaged(ctx, statement, nil, limits)
			var collectErr error
			part, collectErr = postgresJDBCResult(native, statement, &budget)
			if runErr == nil {
				runErr = collectErr
			}
		}
		if !window && runErr == nil && len(native.Columns) > 0 {
			attachInsertTarget(&part, "postgres", statement, native.Columns, &budget)
			if state := addJDBCColumnComments(ctx, item.jdbc, native.Columns, &part, &budget); state != "OPEN" {
				native.TransactionState = state
			}
		}
		part.StatementIndex = index + 1
		part.StartedAt, part.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
		part.ElapsedMS = int(time.Since(started).Milliseconds())
		if !window && runErr == nil && native.Cursor > 0 {
			timeout := QueryTimeout
			if payload.TimeoutMS > 0 {
				timeout = time.Duration(payload.TimeoutMS) * time.Millisecond
			}
			cursor := &jdbcResultCursor{id: s.ids.NewID(), execution: execution, worker: native.Cursor, page: native.CursorPage, statement: statement, index: index + 1, timeout: timeout}
			item.mu.Lock()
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
		sets = append(sets, part)
		*result = part
		result.ResultSets = append([]Result(nil), sets...)
		var failure *jdbcworker.Failure
		known := errors.As(runErr, &failure) && failure.Result.Known && failure.Result.Code == "jdbc_sql_error"
		readCancelled := native.Known && native.Code == "jdbc_result_read_cancelled" && native.TransactionState == "OPEN"
		if native.Known && !native.Dispatched && (native.Code == "jdbc_not_dispatched" || native.Code == "jdbc_cancelled_not_dispatched") && item.ctx.Err() == nil {
			*count = *count - 1
			result.Message = manualStatementNotDispatched(native.Code)
			return "expired"
		}
		if native.Code == "jdbc_busy" && native.Known && !native.Dispatched {
			*count = *count - 1
			result.Message = manualStatementNotDispatched(native.Code)
			return "expired"
		}
		if ctx.Err() != nil && !(known && native.TransactionState == "FAILED" || readCancelled) || runErr != nil && !known && !readCancelled || native.TransactionState != "OPEN" && native.TransactionState != "FAILED" {
			s.closeTransaction(item, "unknown", "unknown", "请核对原会话的执行结果。")
			return "unknown"
		}
		item.mu.Lock()
		item.view.Revision++
		if native.TransactionState == "FAILED" || runErr != nil && !readCancelled {
			item.view.State, item.view.AffectedKnown = "failed", false
			result.TransactionState = "failed"
			item.mu.Unlock()
			return "unknown"
		}
		if readCancelled {
			item.mu.Unlock()
			return "unknown"
		}
		total, _ := new(big.Int).SetString(item.view.UpdatedRows, 10)
		added, _ := new(big.Int).SetString(reportedUpdatedRows(part), 10)
		item.view.UpdatedRows = total.Add(total, added).String()
		item.mu.Unlock()
	}
	return "succeeded"
}
