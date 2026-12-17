package dbworkspace

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

// InspectSQL uses the original connection and never executes the requested SQL
// to discover its effects. The caller seals these facts with its Operation.
func (s *ExecutionSession) InspectSQL(ctx context.Context, actor *auth.User, token, statement string) (ExecutionSQLFacts, error) {
	if !s.valid(ctx, actor, token) {
		s.Close()
		return ExecutionSQLFacts{}, authz.ErrDenied
	}
	if s.connection.Engine == "postgres" {
		if err := postgresWorkspaceAdmission(s.connection, statement); err != nil {
			return ExecutionSQLFacts{}, err
		}
	}
	if err := s.service.checkGateway(ctx, s.connection); err != nil {
		return ExecutionSQLFacts{}, err
	}
	return s.core.inspectSQL(ctx, statement)
}

func (s *executionDatabaseSession) inspectSQL(ctx context.Context, statement string) (ExecutionSQLFacts, error) {
	if s.oracle != nil {
		return s.inspectOracle(ctx, statement)
	}
	if s.mysql != nil {
		return s.inspectMySQL(ctx, statement)
	}
	if !s.op.TryLock() {
		return ExecutionSQLFacts{}, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.failed || executionSQLAdmission(statement, s.jdbcPostgres) != "" {
		return ExecutionSQLFacts{}, ErrConflict
	}
	if ControlledSQLSetting(statement) {
		return s.settingFacts(statement)
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if s.tx != nil {
		facts, err := inspectSQLCatalog(ctx, s.tx, statement, false)
		if err != nil {
			var diagnostic *pgconn.PgError
			if errors.As(err, &diagnostic) && ctx.Err() == nil {
				s.failed = true
				s.revision++
			} else if ctx.Err() != nil || (!errors.Is(err, ErrConflict) && !errors.Is(err, ErrSQLBatch) && !errors.Is(err, ErrSQLResourceScope) && !errors.Is(err, ErrQueryCapability) && !errors.Is(err, sql.ErrNoRows)) {
				s.invalidate()
			}
		}
		return facts, err
	}
	tx, err := s.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ExecutionSQLFacts{}, err
	}
	defer tx.Rollback()
	return inspectSQLCatalog(ctx, tx, statement, false)
}

// executeWithSQLFacts atomically rechecks covered SQL under relation locks and
// consumes the same analyzed statement. Unsupported statements remain manual;
// they retain their existing transaction semantics and gain no auto capability.
func (s *executionDatabaseSession) executeWithSQLFacts(ctx context.Context, statement, fingerprint string) (Result, uint64, error) {
	if s.oracle != nil {
		return s.executeOracle(ctx, statement, 0, fingerprint, false)
	}
	if s.mysql != nil {
		return s.executeMySQL(ctx, statement, 0, fingerprint, false)
	}
	var result Result
	if !s.op.TryLock() {
		return result, 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.failed || fingerprint == "" || executionSQLAdmission(statement, s.jdbcPostgres) != "" {
		return result, s.revision, ErrConflict
	}
	parts := batchStatements(statement)
	if len(parts) == 0 || len(parts) > MaxReadStatements {
		return result, s.revision, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if ControlledSQLSetting(statement) {
		facts, err := s.settingFacts(statement)
		if err != nil || facts.Fingerprint != fingerprint {
			return result, s.revision, ErrConflict
		}
		count := 0
		err = executeStatements(ctx, s.conn, s.tx, parts, &result, &count)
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
	plan, _ := aiSQLPlanFor(statement, false)
	tx := s.tx
	owned := false
	if tx == nil {
		var err error
		tx, err = s.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: !plan.Write})
		if err != nil {
			s.invalidate()
			return result, s.revision, err
		}
		owned = true
		defer tx.Rollback()
	}
	facts, err := inspectSQLCatalog(ctx, tx, statement, true)
	if err != nil {
		if !owned {
			var diagnostic *pgconn.PgError
			if errors.As(err, &diagnostic) {
				s.failed = true
				s.revision++
			}
		}
		return result, s.revision, err
	}
	if facts.Fingerprint != fingerprint {
		return result, s.revision, ErrConflict
	}
	bound := facts.Automatic
	if owned && !plan.Atomic {
		// VACUUM, database DDL and other unsupported/manual SQL must not be
		// silently moved into a transaction that the caller never requested.
		if err := tx.Rollback(); err != nil {
			s.invalidate()
			return result, s.revision, err
		}
		tx = nil
	}
	count := 0
	if bound {
		parts = batchStatements(facts.BoundSQL)
	} else if plan.Atomic {
		parts = batchStatements(facts.BoundSQL)
	}
	err = executeStatementsWithBinding(ctx, s.conn, tx, parts, &result, &count, bound)
	result.StatementCount = count
	if owned && tx != nil {
		if err == nil {
			err = tx.Commit()
			if err == nil {
				returningTransactionResult(&result, "committed", false)
			} else {
				returningTransactionResult(&result, "unknown", true)
			}
		} else {
			_ = tx.Rollback()
			returningTransactionResult(&result, "unknown", true)
		}
	}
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
