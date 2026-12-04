package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

type mysqlQueryer interface {
	resultQueryer
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func mysqlResult(ctx context.Context, q mysqlQueryer, node ast.StmtNode, budget *resultBudget) (Result, error) {
	return mysqlResultOnConn(ctx, nil, q, node, budget)
}

func mysqlResultOnConn(ctx context.Context, conn *sql.Conn, q mysqlQueryer, node ast.StmtNode, budget *resultBudget) (result Result, err error) {
	if conn != nil {
		jdbc := false
		err = conn.Raw(func(raw any) error {
			if original, ok := raw.(*jdbcMySQLConn); ok {
				jdbc = true
				result, err = mysqlJDBCResult(ctx, original.session, node, budget)
				return err
			}
			return nil
		})
		if jdbc || err != nil {
			return result, err
		}
	}
	statement := node.OriginalText()
	started := time.Now()
	defer func() {
		result.StatementSQL = statement
		result.StatementLabel = mysqlStatementLabel(node)
		result.StatementCount = 1
		result.StartedAt = started.UTC().Format(time.RFC3339Nano)
		result.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		result.ElapsedMS = int(time.Since(started).Milliseconds())
		if err != nil {
			mysqlError(&result, err)
		}
	}()
	result.Columns, result.Rows = []string{}, [][]*string{}
	if mysqlReturnsRows(node) {
		rows, queryErr := q.QueryContext(ctx, statement)
		if queryErr != nil {
			return result, queryErr
		}
		types, _ := rows.ColumnTypes()
		result, err = collectBounded(rows, budget)
		if selectStmt, ok := node.(*ast.SelectStmt); ok && err == nil && !result.Truncated {
			result.nativeOrigins = mysqlNativeOrigins(selectStmt, types)
		}
		return result, err
	}
	native, err := q.ExecContext(ctx, statement)
	if err != nil {
		return result, err
	}
	affected, err := native.RowsAffected()
	if err != nil {
		return result, err
	}
	result.Affected = idgen.Long(affected)
	result.CommandTag = mysqlCommandLabel(node)
	result.UpdatedRows = strconv.FormatInt(affected, 10)
	return result, nil
}

// Match the result-tab contract: name a single unambiguous source or DML
// target, and leave complex queries to the UI's numbered result fallback.
// The title is decoration only, never an authorization or affected-row fact.
func mysqlStatementLabel(node ast.StmtNode) string {
	if table := mysqlLabelTable(node); table != nil {
		return table.Name.O
	}
	return ""
}

func mysqlLabelTable(node ast.StmtNode) *ast.TableName {
	var source *ast.TableRefsClause
	switch part := node.(type) {
	case *ast.SelectStmt:
		if part.With != nil {
			return nil
		}
		nested := mysqlLabelSubquery{}
		part.Accept(&nested)
		if nested.found {
			return nil
		}
		source = part.From
	case *ast.InsertStmt:
		source = part.Table
	case *ast.UpdateStmt:
		if part.With != nil || part.MultipleTable {
			return nil
		}
		source = part.TableRefs
	case *ast.DeleteStmt:
		if part.With != nil || part.IsMultiTable {
			return nil
		}
		source = part.TableRefs
	}
	if source == nil || source.TableRefs == nil || source.TableRefs.Right != nil {
		return nil
	}
	left, ok := source.TableRefs.Left.(*ast.TableSource)
	if !ok {
		return nil
	}
	table, ok := left.Source.(*ast.TableName)
	if !ok {
		return nil
	}
	return table
}

type mysqlLabelSubquery struct{ found bool }

func (v *mysqlLabelSubquery) Enter(node ast.Node) (ast.Node, bool) {
	_, nested := node.(*ast.SubqueryExpr)
	v.found = v.found || nested
	return node, v.found
}

func (v *mysqlLabelSubquery) Leave(node ast.Node) (ast.Node, bool) { return node, true }

func mysqlCommandLabel(node ast.StmtNode) string {
	switch node.(type) {
	case *ast.InsertStmt:
		return "INSERT"
	case *ast.UpdateStmt:
		return "UPDATE"
	case *ast.DeleteStmt:
		return "DELETE"
	case *ast.CommitStmt:
		return "COMMIT"
	case *ast.RollbackStmt:
		return "ROLLBACK"
	default:
		return "SQL"
	}
}

func mysqlError(result *Result, err error) {
	var jdbcError *jdbcworker.Failure
	if errors.As(err, &jdbcError) {
		result.ErrorSeverity = "ERROR"
		result.ErrorCode = jdbcError.Result.Code
		if jdbcError.Result.Code == "jdbc_sql_error" && jdbcError.Result.VendorCode > 0 {
			result.ErrorCode = "MYSQL-" + strconv.Itoa(int(jdbcError.Result.VendorCode))
		}
		result.ErrorMessage = boundedDiagnostic(jdbcError.Result.Message)
		result.ErrorDetail = jdbcError.Result.SQLState
		return
	}
	var native *mysql.MySQLError
	if errors.As(err, &native) {
		result.ErrorSeverity = "ERROR"
		result.ErrorCode = "MYSQL-" + strconv.Itoa(int(native.Number))
		result.ErrorMessage = boundedDiagnostic(native.Message)
		result.ErrorDetail = string(native.SQLState[:])
	}
}

// MySQL/MariaDB batches are sequential native autocommit statements. DDL can
// implicitly commit and MyISAM writes cannot be rolled back: never wrap such a
// batch in a Go transaction or report whole-batch rollback/atomicity.
func executeMySQLAutomatic(ctx context.Context, db *sql.DB, engine string, payload preparedSQL, result *Result) (count int, err error) {
	return executeMySQLAutomaticWithBudget(ctx, db, engine, payload, result, &resultBudget{rows: MaxRows, bytes: MaxBytes}, nil)
}

func executeMySQLAutomaticWithBudget(ctx context.Context, db *sql.DB, engine string, payload preparedSQL, result *Result, budget *resultBudget, check func(context.Context) error) (count int, err error) {
	parts, err := mysqlStatements(payload.SQL)
	if err != nil {
		return 0, err
	}
	emptyEnd := mysqlEmptyEnd(parts)
	for _, part := range parts {
		if mysqlControl(part) && emptyEnd == "" || payload.ReadOnly && !mysqlReadOnly(part, true) {
			return 0, ErrTransactionControl
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	settings, err := mysqlSessionSettings(ctx, conn)
	if err != nil {
		return 0, err
	}
	var q mysqlQueryer = conn
	var read *sql.Tx
	if payload.ReadOnly {
		tx, beginErr := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if beginErr != nil {
			return 0, beginErr
		}
		defer tx.Rollback()
		read = tx
		q = tx
	}
	var sets []Result
	truncated := false
	for index, node := range parts {
		if check != nil {
			if err := check(ctx); err != nil {
				return count, err
			}
		}
		count++
		part, runErr := mysqlResultOnConn(ctx, conn, q, node, budget)
		part.ServerVersion = settings.ServerVersion
		part.StatementIndex = index + 1
		if runErr == nil && read == nil {
			var native mysqlObservedSettings
			native, runErr = mysqlSessionSettings(ctx, conn)
			if runErr == nil && native.Automatic {
				if emptyEnd != "" {
					part.TransactionState = emptyEnd + "_acknowledged"
				}
			} else if runErr == nil {
				runErr = ErrConflict
			}
		}
		truncated = truncated || part.Truncated
		sets = append(sets, part)
		*result = part
		result.Truncated = truncated
		result.ResultSets = append([]Result(nil), sets...)
		if runErr != nil {
			return count, runErr
		}
	}
	if read != nil {
		if err := read.Rollback(); err != nil {
			return count, err
		}
		result.TransactionState = "rollback_acknowledged"
		for i := range result.ResultSets {
			result.ResultSets[i].TransactionState = "rollback_acknowledged"
		}
	}
	return count, nil
}
