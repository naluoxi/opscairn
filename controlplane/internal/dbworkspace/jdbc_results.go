package dbworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/sqlcell"
)

var errJDBCCellRead = errors.New("JDBC result value could not be read completely")

func oracleJDBCResult(ctx context.Context, session *jdbcworker.Session, part oracleStatement, budget *resultBudget) (Result, error) {
	started := time.Now()
	result, err := queryJDBC(ctx, session, part.SQL, budget)
	if result.Affected < 0 {
		result.Affected = 0
	}
	result.StatementSQL, result.StatementLabel, result.CommandTag = part.SQL, part.Label, part.Label
	result.StatementCount = 1
	result.StartedAt, result.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
	result.ElapsedMS = int(time.Since(started).Milliseconds())
	if err != nil {
		jdbcOracleError(&result, err)
	}
	return result, err
}

// queryJDBC consumes the original statement on its fixed worker handle. It
// does not infer transaction state or a PostgreSQL command tag from input SQL.
// Connection admission, authorization, sealing and auditing belong to Service.
func queryJDBC(ctx context.Context, session *jdbcworker.Session, statement string, budget *resultBudget) (Result, error) {
	native, err := session.Execute(ctx, statement, nil, jdbcworker.Limits{})
	result, collectErr := collectJDBC(native, budget)
	if err != nil {
		return result, err
	}
	return result, collectErr
}

func collectJDBC(native jdbcworker.Result, budget *resultBudget) (Result, error) {
	result := Result{Columns: []string{}, Rows: [][]*string{}, Affected: idgen.Long(native.Affected), Truncated: native.MoreRows}
	for _, column := range native.Columns {
		result.Columns = append(result.Columns, column.Name)
	}
	// A display cap must not hide a native value failure in an omitted row.
	// Validate the complete bounded response before applying shared UI budgets.
	for _, row := range native.Rows {
		if len(row) != len(native.Columns) {
			return result, jdbcworker.ErrProtocol
		}
		for _, value := range row {
			if value.Kind > jdbcworker.Binary {
				return result, jdbcworker.ErrProtocol
			}
			if value.ReadError {
				result.ErrorCode, result.ErrorSeverity = "jdbc_value_read_error", "ERROR"
				result.ErrorMessage = "数据库值未能完整读取。"
				return result, errJDBCCellRead
			}
		}
	}
	metadata, _ := json.Marshal(result.Columns)
	if len(metadata) > budget.bytes {
		result.Columns = []string{}
		result.Truncated = true
	} else {
		budget.bytes -= len(metadata)
		for _, source := range native.Rows {
			if budget.rows <= 0 {
				result.Truncated = true
				break
			}
			row := make([]*string, len(source))
			for index, value := range source {
				result.Truncated = result.Truncated || value.Truncated
				var text string
				var truncated bool
				switch value.Kind {
				case jdbcworker.Null:
					continue
				case jdbcworker.Text:
					text, truncated = sqlcell.Text(string(value.Data), MaxCellBytes)
				case jdbcworker.Binary:
					text, truncated = sqlcell.Binary(value.Data, MaxCellBytes)
				default:
					return result, jdbcworker.ErrProtocol
				}
				result.Truncated = result.Truncated || truncated
				row[index] = &text
			}
			encoded, _ := json.Marshal(row)
			if len(encoded) > budget.bytes {
				result.Truncated = true
				break
			}
			budget.bytes -= len(encoded)
			budget.rows--
			result.Rows = append(result.Rows, row)
		}
	}
	if native.Code != "ok" && native.Code != "" {
		result.ErrorCode, result.ErrorSeverity = native.SQLState, "ERROR"
		if result.ErrorCode == "" {
			result.ErrorCode = native.Code
		}
		result.ErrorMessage = boundedDiagnostic(native.Message)
	}
	return result, nil
}

func jdbcOracleError(result *Result, err error) bool {
	var failure *jdbcworker.Failure
	if !errors.As(err, &failure) {
		return false
	}
	result.ErrorSeverity = "ERROR"
	result.ErrorCode = failure.Result.Code
	if failure.Result.Code == "jdbc_sql_error" && failure.Result.VendorCode > 0 {
		result.ErrorCode = fmt.Sprintf("ORA-%05d", failure.Result.VendorCode)
	}
	result.ErrorMessage = boundedDiagnostic(failure.Result.Message)
	return true
}
