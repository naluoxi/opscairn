package dbworkspace

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// FullAccessSQLAdmission checks the execution-tool shape, not SQL effects or
// database authority. Managed transactions must still use the lifecycle tools.
func FullAccessSQLAdmission(statement string) string {
	_, code := fullAccessSQLStatements(statement)
	return code
}

func fullAccessSQLStatements(statement string) ([]string, string) {
	return fullAccessSQLStatementsForJDBC(statement, false)
}

func fullAccessSQLStatementsForJDBC(statement string, jdbc bool) ([]string, string) {
	if strings.TrimSpace(statement) == "" || len(statement) > 64*1024 || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return nil, "invalid_sql"
	}
	if err := postgresStatementAdmission(statement, jdbc); err != nil {
		if err == ErrSQLReturningUnsupported {
			return nil, "sql_returning_unsupported"
		}
		return nil, "invalid_sql"
	}
	if transactionControlSQL(statement) {
		return nil, "sql_transaction_tool_required"
	}
	parts := batchStatements(statement)
	if len(parts) == 0 || len(parts) > MaxReadStatements {
		return nil, "invalid_sql"
	}
	return parts, ""
}

// executeFullAccess uses the existing connection and its actual database role.
// It neither inspects catalog effects nor wraps nominal reads in READ ONLY.
// The caller has already consumed a server-owned Full access Operation.
func (s *executionDatabaseSession) executeFullAccess(ctx context.Context, statement string, revision uint64) (Result, uint64, error) {
	if s.oracle != nil {
		return s.executeOracle(ctx, statement, revision, "", true)
	}
	if s.mysql != nil {
		return s.executeMySQL(ctx, statement, revision, "", true)
	}
	var result Result
	if !s.op.TryLock() {
		return result, 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.failed || revision != s.revision {
		return result, s.revision, ErrConflict
	}
	parts, code := fullAccessSQLStatementsForJDBC(statement, s.jdbcPostgres)
	if code != "" {
		return result, s.revision, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return result, s.revision, ctx.Err()
	}
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	count := 0
	err := executeStatements(ctx, s.conn, s.tx, parts, &result, &count)
	result.StatementCount = count
	s.revision++
	if err != nil {
		var diagnostic *pgconn.PgError
		if errors.As(err, &diagnostic) && ctx.Err() == nil {
			s.failed = s.tx != nil
		} else {
			s.invalidate()
		}
	}
	return result, s.revision, err
}
