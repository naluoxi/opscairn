package dbworkspace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var ErrReadOnlySQL = errors.New("only supported read-only queries are allowed")

// QueryReadOnly opens an independent physical connection at the sealed target
// version. It never borrows an execution or manual workspace transaction. The
// caller still owns operation admission, auditing and AI result limits.
func (s *Service) QueryReadOnly(ctx context.Context, actor *auth.User, token string, connection idgen.ID, expectedVersion idgen.Long, statement string) (Result, error) {
	return s.queryReadOnly(ctx, actor, token, nil, connection, expectedVersion, statement)
}

func (s *Service) QueryReadOnlyDirect(ctx context.Context, actor *auth.User, check func(context.Context) error, connection idgen.ID, expectedVersion idgen.Long, statement string) (Result, error) {
	return s.queryReadOnly(ctx, actor, "", &directGrant{check}, connection, expectedVersion, statement)
}

func (s *Service) queryReadOnly(ctx context.Context, actor *auth.User, token string, grant *directGrant, connection idgen.ID, expectedVersion idgen.Long, statement string) (Result, error) {
	if expectedVersion <= 0 {
		return Result{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	c, err := s.connection(ctx, actor, connection, false)
	if err != nil {
		return Result{}, err
	}
	if err := validateIndependentQuery(c, statement); err != nil {
		return Result{}, err
	}
	if c.Version != expectedVersion {
		return Result{}, ErrConflict
	}
	c.bindExecution(token, grant, false)
	check := func(ctx context.Context) error {
		if !s.validConnection(ctx, actor, c) {
			return authz.ErrDenied
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return Result{}, err
	}
	release, err := s.slot(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.execution.query", fmt.Sprint(connection), auth.UserAudit(actor.ID, "requested", "")); err != nil {
		return Result{}, err
	}
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				checkCtx, stop := context.WithTimeout(ctx, 3*time.Second)
				err := check(checkCtx)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	result, err := s.queryReadOnlyStatement(ctx, c, statement, check, &budget)
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if accessErr := check(ctx); accessErr != nil {
		return Result{}, accessErr
	}
	return result, err
}

func validateIndependentQuery(c Connection, statement string) error {
	if c.JDBCDriverID != "" && c.Engine != "postgres" && !isMySQL(c.Engine) && c.Engine != "oracle" {
		return ErrJDBCAdmission
	}
	if isMySQL(c.Engine) {
		return validateIndependentMySQLQuery(c.Database, statement)
	}
	return independentQueryError(QuerySQLAdmissionForEngine(c.Engine, statement))
}

func independentQueryError(code string) error {
	switch code {
	case "":
		return nil
	case "invalid_query_sql":
		return ErrInvalid
	case "sql_read_only_side_effect":
		return ErrReadOnlySQL
	case "sql_resource_scope_unavailable":
		return ErrSQLResourceScope
	default:
		return ErrQueryCapability
	}
}

func planReadOnlyBatch(c Connection, statement string) (SQLPlan, error) {
	var plan SQLPlan
	switch {
	case c.Engine == "postgres":
		plan = planSQL(statement)
	case isMySQL(c.Engine):
		var err error
		plan, err = mysqlPlan(statement)
		if err != nil {
			return SQLPlan{}, ErrReadOnlySQL
		}
	default:
		return SQLPlan{}, authz.ErrDenied
	}
	if plan.HasControls || len(plan.Steps) == 0 || len(plan.Steps) > MaxReadStatements {
		return SQLPlan{}, ErrReadOnlySQL
	}
	for _, step := range plan.Steps {
		if err := validateIndependentQuery(c, step.SQL); err != nil {
			return SQLPlan{}, ErrReadOnlySQL
		}
	}
	return plan, nil
}

func (s *Service) executeReadOnlyBatch(ctx context.Context, c Connection, plan SQLPlan, check func(context.Context) error) (result Result, count int, err error) {
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	for index, step := range plan.Steps {
		started := time.Now()
		part, runErr := s.queryReadOnlyStatement(ctx, c, step.SQL, check, &budget)
		if ctx.Err() != nil {
			runErr = ctx.Err()
		} else if accessErr := check(ctx); accessErr != nil {
			runErr = accessErr
		}
		if runErr != nil {
			// The failed statement may have returned data before cancellation
			// or revocation. Only publish rows from completed statements.
			part = Result{Columns: []string{}, Rows: [][]*string{}}
			part.Message = "此语句未完成，后续语句未执行。"
			safeError(&part, runErr)
		}
		finished := time.Now()
		count++
		part.ResultSets = nil
		part.StatementIndex, part.StatementSQL = index+1, step.SQL
		part.StartedAt = started.UTC().Format(time.RFC3339Nano)
		part.FinishedAt = finished.UTC().Format(time.RFC3339Nano)
		part.ElapsedMS = int(finished.Sub(started).Milliseconds())
		if len(plan.Steps) == 1 {
			result = part
		} else {
			result.ResultSets = append(result.ResultSets, part)
			result.Truncated = result.Truncated || part.Truncated
		}
		if runErr != nil {
			safeError(&result, runErr)
			return result, count, runErr
		}
	}
	return result, count, nil
}

func (s *Service) queryReadOnlyStatement(ctx context.Context, c Connection, statement string, check func(context.Context) error, budget *resultBudget) (Result, error) {
	if err := check(ctx); err != nil {
		return Result{}, err
	}
	db, err := s.open(ctx, c)
	if err != nil {
		return Result{}, ErrRemote
	}
	defer db.Close()
	switch {
	case c.Engine == "oracle":
		return guardedOracleQuery(ctx, db, statement, check)
	case isMySQL(c.Engine):
		return guardedMySQLQueryWithBudget(ctx, db, c.Database, statement, check, budget)
	default:
		return readOnlyQueryWithBudget(ctx, db, statement, check, budget)
	}
}

// A fresh read-only transaction is shared by independent AI queries and manual
// read-only connections. The application rejects explicit session-control and
// advisory-lock calls before connecting. PostgreSQL checks data privileges.
func postgresQueryAdmission(statement string) string {
	if strings.TrimSpace(statement) == "" || len(statement) > 64*1024 || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return "invalid_query_sql"
	}
	roots, err := aiSQLRoots(statement)
	if err != nil || len(roots) != 1 || (roots[0]["SelectStmt"] == nil && roots[0]["VariableShowStmt"] == nil) {
		return "invalid_query_sql"
	}
	if postgresReadOnlySideEffect(roots[0]) {
		return "sql_read_only_side_effect"
	}
	return ""
}

func postgresReadOnlySideEffect(node any) bool {
	switch n := node.(type) {
	case map[string]any:
		if call, ok := n["FuncCall"].(map[string]any); ok {
			parts, _ := call["funcname"].([]any)
			if len(parts) == 3 {
				// PostgreSQL also accepts current_database.schema.function.
				parts = parts[1:]
			}
			if name, valid := aiName(parts); valid && (name.Schema == "" || name.Schema == "pg_catalog") {
				switch name.Name {
				case "pg_cancel_backend", "pg_terminate_backend",
					"pg_advisory_lock", "pg_advisory_lock_shared", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared",
					"pg_try_advisory_lock", "pg_try_advisory_lock_shared", "pg_try_advisory_xact_lock", "pg_try_advisory_xact_lock_shared",
					"pg_advisory_unlock", "pg_advisory_unlock_shared", "pg_advisory_unlock_all":
					return true
				}
			}
		}
		for _, child := range n {
			if postgresReadOnlySideEffect(child) {
				return true
			}
		}
	case []any:
		for _, child := range n {
			if postgresReadOnlySideEffect(child) {
				return true
			}
		}
	}
	return false
}

func readOnlyQueryWithBudget(ctx context.Context, db *sql.DB, statement string, check func(context.Context) error, budget *resultBudget) (result Result, err error) {
	if err := independentQueryError(postgresQueryAdmission(statement)); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	// Own the transaction on this dedicated connection. sql.Tx starts an
	// asynchronous rollback on cancellation; its concurrent Close can return
	// before the driver connection has actually left the pool.
	_, err = conn.ExecContext(ctx, "BEGIN READ ONLY")
	if err != nil {
		safeError(&result, err)
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return result, err
	}
	defer func() {
		cleanupErr := rollbackReadOnly(conn)
		if err == nil {
			err = cleanupErr
			if err != nil {
				safeError(&result, err)
			} else {
				result.TransactionState = "rolled_back"
			}
		}
	}()
	if check != nil {
		if err := check(ctx); err != nil {
			return result, err
		}
	}
	result, err = queryResult(ctx, conn, conn, statement, budget)
	result.StatementCount = 1
	result.StatementIndex = 1
	result.UpdatedRows = reportedUpdatedRows(result)
	if err != nil {
		safeError(&result, err)
		return result, err
	}
	return result, nil
}

// Cleanup has its own bounded context so request cancellation cannot skip it.
// An unsuccessful rollback must never put an uncertain transaction in the pool.
func rollbackReadOnly(conn *sql.Conn) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := conn.ExecContext(ctx, "ROLLBACK")
	if err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	return err
}
