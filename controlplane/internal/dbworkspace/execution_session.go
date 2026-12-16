package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// executionDatabaseSession is a pinned connection primitive for a future
// Operation-owned execution session. It has no HTTP/AI entry point and never
// borrows an existing manual workspace transaction. Its owner must authorize,
// seal and audit each action before invoking these methods.
type executionDatabaseSession struct {
	op           sync.Mutex
	ctx          context.Context
	cancel       context.CancelFunc
	conn         *sql.Conn
	tx           *sql.Tx
	revision     uint64
	failed       bool
	lost         bool
	mysql        *mysqlExecutionState
	oracle       *oracleExecutionState
	jdbcPostgres bool
}

func openExecutionDatabaseSession(lifetime context.Context, db *sql.DB) (*executionDatabaseSession, error) {
	return openExecutionDatabaseSessionForEngine(lifetime, db, "postgres")
}

func openExecutionDatabaseSessionForEngine(lifetime context.Context, db *sql.DB, engine string) (*executionDatabaseSession, error) {
	if db == nil || lifetime.Err() != nil {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithCancel(lifetime)
	openCtx, stop := context.WithTimeout(ctx, QueryTimeout)
	defer stop()
	conn, err := db.Conn(openCtx)
	if err != nil {
		cancel()
		return nil, remoteError(err)
	}
	s := &executionDatabaseSession{ctx: ctx, cancel: cancel, conn: conn, revision: 1}
	if isMySQL(engine) {
		s.mysql = &mysqlExecutionState{}
	}
	if err := conn.Raw(func(raw any) error {
		var done <-chan struct{}
		switch original := raw.(type) {
		case *jdbcPostgresConn:
			s.jdbcPostgres = true
			done = original.session.Done()
		case *jdbcMySQLConn:
			done = original.session.Done()
		case *jdbcOracleConn:
			done = original.session.Done()
			s.oracle = &oracleExecutionState{connection: original}
		}
		if done != nil {
			go func() {
				select {
				case <-ctx.Done():
				case <-done:
					cancel()
				}
			}()
		}
		return nil
	}); err != nil {
		cancel()
		_ = conn.Close()
		return nil, err
	}
	if s.mysql != nil {
		if _, err := s.mySQLFacts(openCtx, ""); err != nil {
			cancel()
			_ = conn.Close()
			return nil, err
		}
	}
	if engine == "oracle" {
		if s.oracle == nil {
			cancel()
			_ = conn.Close()
			return nil, ErrJDBCAdmission
		}
		if err := s.oracle.initialize(); err != nil {
			cancel()
			_ = conn.Close()
			return nil, err
		}
	}
	// Parent lifetime cancellation releases the connection even when no command
	// is running. The wrapper does not reconnect or acquire another connection.
	context.AfterFunc(ctx, func() {
		s.op.Lock()
		defer s.op.Unlock()
		s.invalidate()
	})
	return s, nil
}

func (s *executionDatabaseSession) valid() bool {
	return !s.lost && s.ctx.Err() == nil
}

func (s *executionDatabaseSession) invalidate() {
	if s.lost {
		return
	}
	s.lost = true
	s.revision++
	s.cancel()
	if s.tx != nil {
		_ = s.tx.Rollback()
		s.tx = nil
	}
	_ = s.conn.Close()
}

func (s *executionDatabaseSession) close() {
	s.cancel()
	s.op.Lock()
	defer s.op.Unlock()
	s.invalidate()
}

func (s *executionDatabaseSession) begin(ctx context.Context) (uint64, error) {
	if s.oracle != nil {
		return s.beginOracle(ctx)
	}
	if s.mysql != nil {
		return s.beginMySQL(ctx)
	}
	if !s.op.TryLock() {
		return 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.tx != nil || ctx.Err() != nil {
		return s.revision, ErrConflict
	}
	// BeginTx's context owns the entire transaction. Do not use the tool-call
	// context here: returning from one tool must not roll back the transaction.
	stop := context.AfterFunc(ctx, s.cancel)
	timer := time.AfterFunc(QueryTimeout, s.cancel)
	defer timer.Stop()
	tx, err := s.conn.BeginTx(s.ctx, nil)
	stop()
	if err != nil {
		s.invalidate()
		return s.revision, ErrRemote
	}
	s.tx, s.failed = tx, false
	if ctx.Err() != nil || s.ctx.Err() != nil {
		s.invalidate()
		return s.revision, ErrConflict
	}
	s.revision++
	return s.revision, nil
}

func (s *executionDatabaseSession) execute(ctx context.Context, statement string) (Result, uint64, error) {
	if s.oracle != nil {
		return s.executeOracle(ctx, statement, 0, "", false)
	}
	if s.mysql != nil {
		return s.executeMySQL(ctx, statement, 0, "", false)
	}
	var result Result
	if !s.op.TryLock() {
		return result, 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.failed {
		return result, s.revision, ErrConflict
	}
	if len(statement) > 64*1024 {
		return result, s.revision, ErrInvalid
	}
	parts := batchStatements(statement)
	if len(parts) == 0 || len(parts) > MaxReadStatements {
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
	var err error
	if s.tx == nil && readOnlySQL(statement) {
		// Preserve the pinned physical connection while protecting automatic
		// reads with PostgreSQL's own READ ONLY transaction boundary.
		var read *sql.Tx
		read, err = s.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err == nil {
			err = executeStatements(ctx, s.conn, read, parts, &result, &count)
			if err == nil {
				err = read.Commit()
			} else {
				_ = read.Rollback()
			}
		}
	} else {
		err = executeStatements(ctx, s.conn, s.tx, parts, &result, &count)
	}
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

// end binds approval to the exact transaction revision. A COMMIT failure is
// unknown, invalidates the session, and can never be retried on a new connection.
func (s *executionDatabaseSession) end(ctx context.Context, revision uint64, commit bool) (string, error) {
	if s.oracle != nil {
		return s.endOracle(ctx, revision, commit)
	}
	if s.mysql != nil {
		return s.endMySQL(ctx, revision, commit)
	}
	if !s.op.TryLock() {
		return "", ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.tx == nil || revision != s.revision || (commit && s.failed) || ctx.Err() != nil {
		return "", ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, s.cancel)
	defer stop()
	var err error
	if commit {
		err = s.tx.Commit()
	} else {
		err = s.tx.Rollback()
	}
	s.tx = nil
	s.revision++
	if err != nil {
		s.invalidate()
		return "unknown", ErrRemote
	}
	s.failed = false
	if commit {
		return "committed", nil
	}
	return "rolled_back", nil
}
