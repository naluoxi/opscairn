package dbworkspace

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// manual records the managed client mode, not MySQL's native IN_TRANS flag.
// DDL and deadlocks can end a native transaction without changing this mode.
type mysqlExecutionState struct {
	manual     bool
	connection uint64
	database   string
	role       string
	version    string
}

func (s *executionDatabaseSession) mySQLFacts(ctx context.Context, statement string) (ExecutionSQLFacts, error) {
	var facts ExecutionSQLFacts
	settings, err := mysqlSessionSettings(ctx, s.conn)
	if err != nil || settings.Automatic == s.mysql.manual {
		return facts, ErrConflict
	}
	s.mysql.version = settings.ServerVersion
	var connection uint64
	if err := s.conn.QueryRowContext(ctx, "SELECT CONNECTION_ID(),DATABASE(),CURRENT_USER()").Scan(&connection, &facts.Database, &facts.Role); err != nil {
		return facts, err
	}
	if connection == 0 || facts.Database == "" || facts.Role == "" {
		return facts, ErrConflict
	}
	if s.mysql.connection == 0 {
		s.mysql.connection, s.mysql.database, s.mysql.role = connection, facts.Database, facts.Role
	} else if connection != s.mysql.connection || facts.Database != s.mysql.database || facts.Role != s.mysql.role {
		return facts, ErrConflict
	}
	// The supported parser mode and non-chaining lifecycle must still match
	// their connection initialization. Never reset a changed setting silently.
	rows, err := s.conn.QueryContext(ctx, "SHOW SESSION VARIABLES WHERE Variable_name IN ('sql_mode','completion_type')")
	if err != nil {
		return facts, err
	}
	proof := make(map[string]string)
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			rows.Close()
			return facts, err
		}
		proof[strings.ToLower(name)] = strings.ToUpper(value)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return facts, err
	}
	if proof["completion_type"] != "NO_CHAIN" && proof["completion_type"] != "0" {
		return facts, ErrConflict
	}
	mode := strings.Split(proof["sql_mode"], ",")
	if len(mode) != 2 || !strings.Contains(","+proof["sql_mode"]+",", ",STRICT_TRANS_TABLES,") || !strings.Contains(","+proof["sql_mode"]+",", ",NO_ENGINE_SUBSTITUTION,") {
		return facts, ErrConflict
	}
	parts, _ := mysqlStatements(statement)
	facts.Automatic = len(parts) == 1 && mysqlAITableFreeRead(parts[0])
	if !facts.Automatic {
		facts.Code = "sql_capability_unavailable"
	}
	encoded, _ := json.Marshal([]any{connection, facts.Database, facts.Role, s.revision, settings, proof, statement})
	digest := sha256.Sum256(encoded)
	facts.Fingerprint = hex.EncodeToString(digest[:])
	return facts, nil
}

func (s *executionDatabaseSession) inspectMySQL(ctx context.Context, statement string) (ExecutionSQLFacts, error) {
	if !s.op.TryLock() {
		return ExecutionSQLFacts{}, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || mysqlAIAdmission(statement, false) != "" {
		return ExecutionSQLFacts{}, ErrQueryCapability
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	facts, err := s.mySQLFacts(ctx, statement)
	if err != nil {
		s.invalidate()
	} else if !mysqlAIResourceScope(statement, facts.Database) {
		return ExecutionSQLFacts{}, ErrSQLResourceScope
	}
	if err == nil {
		var guard *mysqlReadGuard
		facts, guard, err = s.mySQLReadFacts(ctx, statement, facts)
		if guard != nil && guard.close() != nil && err == nil {
			err = ErrRemote
		}
	}
	return facts, err
}

func (s *executionDatabaseSession) beginMySQL(ctx context.Context) (uint64, error) {
	if !s.op.TryLock() {
		return 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || s.mysql.manual || ctx.Err() != nil {
		return s.revision, ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if _, err := s.mySQLFacts(ctx, ""); err != nil {
		s.invalidate()
		return s.revision, err
	}
	if _, err := s.conn.ExecContext(ctx, "SET autocommit=0"); err != nil {
		s.invalidate()
		return s.revision, ErrRemote
	}
	s.mysql.manual = true
	if _, err := s.mySQLFacts(ctx, ""); err != nil {
		s.invalidate()
		return s.revision, err
	}
	s.revision++
	return s.revision, nil
}

func (s *executionDatabaseSession) executeMySQL(ctx context.Context, statement string, revision uint64, fingerprint string, full bool) (result Result, next uint64, err error) {
	if !s.op.TryLock() {
		return result, 0, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || revision != 0 && s.revision != revision {
		return result, s.revision, ErrConflict
	}
	if mysqlAIAdmission(statement, full) != "" {
		return result, s.revision, ErrQueryCapability
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	facts, err := s.mySQLFacts(ctx, statement)
	if err != nil {
		s.invalidate()
		return result, s.revision, err
	}
	if !full {
		var guard *mysqlReadGuard
		facts, guard, err = s.mySQLReadFacts(ctx, statement, facts)
		if err != nil {
			return result, s.revision, err
		}
		if guard != nil {
			defer func() {
				if guard.close() != nil && err == nil {
					err = ErrRemote
				}
				next = s.revision
			}()
		}
	}
	if !full && (fingerprint == "" || facts.Fingerprint != fingerprint) {
		return result, s.revision, ErrConflict
	}
	if !full && !mysqlAIResourceScope(statement, facts.Database) {
		return result, s.revision, ErrSQLResourceScope
	}
	if !full && facts.Automatic && !s.mysql.manual {
		read, beginErr := s.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if beginErr != nil {
			s.invalidate()
			return result, s.revision, ErrRemote
		}
		s.mysql.manual = true
		defer func() {
			if read.Rollback() != nil {
				s.invalidate()
				err = ErrRemote
			} else {
				s.mysql.manual = false
				if _, stateErr := s.mySQLFacts(ctx, ""); stateErr != nil {
					s.invalidate()
					err = ErrRemote
				} else if err == nil {
					result.TransactionState = "rollback_acknowledged"
					for i := range result.ResultSets {
						result.ResultSets[i].TransactionState = "rollback_acknowledged"
					}
				}
			}
			next = s.revision
		}()
	}
	parts, _ := mysqlStatements(statement)
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var sets []Result
	truncated := false
	for index, node := range parts {
		part, runErr := mysqlResultOnConn(ctx, s.conn, s.conn, node, &budget)
		part.StatementIndex = index + 1
		part.ServerVersion = s.mysql.version
		if part.TransactionState == "" {
			part.TransactionState = "unknown"
		}
		sets = append(sets, part)
		truncated = truncated || part.Truncated
		result = part
		result.Truncated = truncated
		result.ResultSets = append([]Result(nil), sets...)
		result.StatementCount = index + 1
		result.UpdatedRows = reportedUpdatedRows(result)
		s.revision++
		if _, stateErr := s.mySQLFacts(ctx, ""); stateErr != nil {
			s.invalidate()
			return result, s.revision, ErrRemote
		}
		if runErr != nil {
			var diagnostic *jdbcworker.Failure
			if ctx.Err() != nil || !errors.As(runErr, &diagnostic) || !diagnostic.Result.Known || diagnostic.Result.Code != "jdbc_sql_error" {
				s.invalidate()
			}
			return result, s.revision, runErr
		}
	}
	return result, s.revision, nil
}

func (s *executionDatabaseSession) endMySQL(ctx context.Context, revision uint64, commit bool) (string, error) {
	if !s.op.TryLock() {
		return "", ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() || !s.mysql.manual || s.revision != revision || ctx.Err() != nil {
		return "", ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if _, err := s.mySQLFacts(ctx, ""); err != nil {
		s.invalidate()
		return "unknown", err
	}
	command, outcome := "ROLLBACK", "rollback_acknowledged"
	if commit {
		command, outcome = "COMMIT", "commit_acknowledged"
	}
	if _, err := s.conn.ExecContext(ctx, command); err != nil {
		s.invalidate()
		return "unknown", ErrRemote
	}
	s.mysql.manual = false
	if _, err := s.mySQLFacts(ctx, ""); err != nil {
		s.invalidate()
		return "unknown", err
	}
	s.revision++
	return outcome, nil
}

func (s *executionDatabaseSession) mySQLSessionContext(ctx context.Context) (ExecutionSessionContext, error) {
	result := unknownExecutionSessionContext()
	if !s.op.TryLock() {
		return result, ErrBusy
	}
	defer s.op.Unlock()
	if !s.valid() {
		return result, nil
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if _, err := s.mySQLFacts(ctx, ""); err != nil {
		s.invalidate()
		return result, err
	}
	result = ExecutionSessionContext{State: "active", TransactionState: "unknown"}
	// The preceding fixed facts refreshed the original driver's server status.
	// Managed manual mode, isolation and read-only defaults are separate facts.
	err := s.conn.Raw(func(raw any) error {
		if original, ok := raw.(*jdbcMySQLConn); ok {
			switch original.state {
			case "idle":
				result.TransactionState = "idle"
			case "active":
				result.TransactionState = "in_transaction"
			}
		}
		return nil
	})
	return result, err
}
