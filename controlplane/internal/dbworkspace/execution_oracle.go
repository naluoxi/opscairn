package dbworkspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// The managed mode does not prove Oracle's native transaction state: DDL can
// commit implicitly and an autonomous routine can have independent effects.
type oracleExecutionState struct {
	connection *jdbcOracleConn
	nonce      string
}

func (o *oracleExecutionState) initialize() error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	o.nonce = hex.EncodeToString(nonce[:])
	return nil
}

func (s *executionDatabaseSession) oracleFacts(statement string) ExecutionSQLFacts {
	encoded, _ := json.Marshal([]any{s.oracle.nonce, s.revision, s.oracle.connection.manual, statement})
	digest := sha256.Sum256(encoded)
	// This seals only the original session/revision/SQL. It deliberately grants
	// no automatic object/effect capability; Request/Help retain final approval.
	return ExecutionSQLFacts{Fingerprint: hex.EncodeToString(digest[:]), Code: "sql_capability_unavailable"}
}

func (s *executionDatabaseSession) inspectOracle(ctx context.Context, statement string) (ExecutionSQLFacts, error) {
	if !s.op.TryLock() {
		return ExecutionSQLFacts{}, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || ctx.Err() != nil || oracleAIAdmission(statement, false) != "" {
		return ExecutionSQLFacts{}, ErrQueryCapability
	}
	return s.oracleFacts(statement), nil
}

func (s *executionDatabaseSession) beginOracle(ctx context.Context) (uint64, error) {
	if !s.op.TryLock() {
		return 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.oracle.connection.manual || ctx.Err() != nil {
		return s.revision, ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if err := s.oracle.connection.begin(ctx); err != nil {
		s.invalidate()
		return s.revision, ErrRemote
	}
	s.revision++
	return s.revision, nil
}

func (s *executionDatabaseSession) executeOracle(ctx context.Context, statement string, revision uint64, fingerprint string, full bool) (result Result, next uint64, err error) {
	if !s.op.TryLock() {
		return result, 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || ctx.Err() != nil || revision != 0 && s.revision != revision {
		return result, s.revision, ErrConflict
	}
	if oracleAIAdmission(statement, full) != "" {
		return result, s.revision, ErrQueryCapability
	}
	if !full && (fingerprint == "" || fingerprint != s.oracleFacts(statement).Fingerprint) {
		return result, s.revision, ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	parts, _ := oracleStatements(statement)
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var sets []Result
	truncated := false
	for index, statement := range parts {
		part, runErr := oracleJDBCResult(ctx, s.oracle.connection.session, statement, &budget)
		part.StatementIndex, part.TransactionState = index+1, "unknown"
		sets = append(sets, part)
		truncated = truncated || part.Truncated
		result = part
		result.ResultSets, result.Truncated = append([]Result(nil), sets...), truncated
		result.StatementCount = index + 1
		result.UpdatedRows = reportedUpdatedRows(result)
		s.revision++
		if runErr != nil {
			var native *jdbcworker.Failure
			if ctx.Err() != nil || !errors.As(runErr, &native) || !native.Result.Known || native.Result.Code != "jdbc_sql_error" || native.Result.VendorCode <= 0 {
				s.invalidate()
			}
			return result, s.revision, runErr
		}
	}
	return result, s.revision, nil
}

func (s *executionDatabaseSession) endOracle(ctx context.Context, revision uint64, commit bool) (string, error) {
	if !s.op.TryLock() {
		return "", ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || !s.oracle.connection.manual || s.revision != revision || ctx.Err() != nil {
		return "", ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if err := s.oracle.connection.finish(ctx, commit); err != nil || ctx.Err() != nil {
		s.invalidate()
		return "unknown", ErrRemote
	}
	s.revision++
	if commit {
		return "commit_acknowledged", nil
	}
	return "rollback_acknowledged", nil
}

func (s *executionDatabaseSession) oracleSessionContext(ctx context.Context) (ExecutionSessionContext, error) {
	if !s.op.TryLock() {
		return unknownExecutionSessionContext(), ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() {
		return unknownExecutionSessionContext(), nil
	}
	if ctx.Err() != nil {
		return unknownExecutionSessionContext(), ctx.Err()
	}
	// No observation SQL, transaction changes or fabricated native flags.
	return ExecutionSessionContext{State: "active", TransactionState: "unknown"}, nil
}
