package dbworkspace

import (
	"context"
	"errors"
	"math/big"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

func (item *transactionSession) endOracleJDBCTransaction(ctx context.Context, commit bool) error {
	if err := item.closeNativeCursors(ctx); err != nil {
		return err
	}
	statement := "ROLLBACK"
	if commit {
		statement = "COMMIT"
	}
	// Send the original end command once, including an idle manual session.
	// Acknowledgement never claims every prior effect was transactional.
	_, err := item.jdbc.Execute(ctx, statement, nil, jdbcworker.Limits{})
	return err
}

func (s *Service) executeOracleJDBCInTransaction(ctx context.Context, item *transactionSession, execution idgen.ID, payload preparedSQL, result *Result, count *int) string {
	if item.jdbc == nil {
		return "expired"
	}
	parts, err := oracleStatements(payload.SQL)
	if err != nil {
		return "expired"
	}
	for _, part := range parts {
		if part.Denied || part.Control != "" {
			return "expired"
		}
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var sets []Result
	truncated := false
	for index, statement := range parts {
		*count = *count + 1
		var part Result
		var runErr error
		if statement.Query {
			started := time.Now()
			limits := jdbcworker.Limits{Rows: min(100, budget.rows), CellBytes: MaxCellBytes, ResultBytes: max(1024, budget.bytes)}
			if budget.bytes < 32*1024 {
				limits.Rows = 0
			}
			native, err := item.jdbc.ExecutePaged(ctx, statement.SQL, nil, limits)
			part, runErr = nativeSelectResult(native, "oracle", statement.SQL, &budget, err)
			part.StatementIndex, part.CursorPage = index+1, idgen.Long(native.CursorPage)
			part.StartedAt, part.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
			part.ElapsedMS = int(time.Since(started).Milliseconds())
			if runErr == nil {
				runErr = addOracleColumnComments(ctx, item.jdbc, statement, &part, &budget)
				if runErr == nil {
					s.retainSelectCursor(item, execution, payload, native, &part)
				} else {
					part.Rows = nil
					jdbcOracleError(&part, runErr)
				}
			}
			if native.Known && !native.Dispatched && (native.Code == "jdbc_busy" || native.Code == "jdbc_cancelled_not_dispatched" || native.Code == "jdbc_not_dispatched") {
				*count = *count - 1
				result.Message = manualStatementNotDispatched(native.Code)
				return "expired"
			}
		} else {
			part, runErr = oracleJDBCResult(ctx, item.jdbc, statement, &budget)
		}
		part.StatementIndex, part.TransactionState = index+1, "unknown"
		part.TransactionID = item.view.ID
		sets = append(sets, part)
		truncated = truncated || part.Truncated
		*result = part
		result.ResultSets, result.Truncated = append([]Result(nil), sets...), truncated
		var native *jdbcworker.Failure
		knownSQL := errors.As(runErr, &native) && native.Result.Known && native.Result.Code == "jdbc_sql_error" && native.Result.VendorCode > 0
		if ctx.Err() != nil || runErr != nil && !knownSQL {
			s.closeTransaction(item, "unknown", "unknown", "后续语句未执行，请核对原会话状态。")
			return "unknown"
		}
		item.mu.Lock()
		item.view.NativeState = "unknown"
		item.view.Revision++
		if statement.DDL {
			// Oracle DDL can commit before failing. This is a client segment
			// counter, never a pending-write or reversible-effects ledger.
			item.view.SQLSequence = "0"
		} else if runErr == nil {
			sequence, ok := new(big.Int).SetString(item.view.SQLSequence, 10)
			if !ok {
				sequence = new(big.Int)
			}
			item.view.SQLSequence = sequence.Add(sequence, big.NewInt(1)).String()
		}
		total, _ := new(big.Int).SetString(item.view.UpdatedRows, 10)
		added, _ := new(big.Int).SetString(reportedUpdatedRows(part), 10)
		total.Add(total, added)
		item.view.UpdatedRows = total.String()
		item.view.AffectedKnown = false
		item.mu.Unlock()
		if runErr != nil {
			return "unknown"
		}
	}
	return "succeeded"
}
