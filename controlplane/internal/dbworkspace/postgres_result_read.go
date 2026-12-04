package dbworkspace

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// This is a new execution, not a continuation of the original result snapshot.
// The client supplies only the saved result and action, never replacement SQL.
type ResultReexecution struct {
	SQL       string `json:"sql"`
	Action    string `json:"action"`
	Returning bool   `json:"returning"`
	Manual    bool   `json:"manual"`
}

type preparedResultRead struct {
	Execution            idgen.ID   `json:"execution"`
	Statement            int        `json:"statement"`
	Action               string     `json:"action"`
	Offset               idgen.Long `json:"offset"`
	Limit                int        `json:"limit"`
	Page                 idgen.Long `json:"page"`
	Returning            bool       `json:"returning"`
	RequiresConfirmation bool       `json:"requires_confirmation,omitempty"`
	TransactionRevision  idgen.Long `json:"transaction_revision,omitempty"`
}

func resultStatement(result Result, index int) (Result, bool) {
	if index < 1 {
		return Result{}, false
	}
	if len(result.ResultSets) == 0 {
		return result, index == 1
	}
	if index > len(result.ResultSets) {
		return Result{}, false
	}
	return result.ResultSets[index-1], true
}

func attachResultReads(result *Result, execution idgen.ID, succeeded bool) {
	if result.RereadAvailable && succeeded {
		result.ReadExecutionID, result.ReadStatementIndex = execution, max(1, result.StatementIndex)
	} else {
		result.RereadAvailable = false
	}
	for i := range result.ResultSets {
		part := &result.ResultSets[i]
		if part.RereadAvailable && succeeded {
			part.ReadExecutionID, part.ReadStatementIndex = execution, i+1
		} else {
			part.RereadAvailable = false
		}
	}
}

func resultReadStatementSupported(engine, statement string, returning bool) bool {
	if engine == "postgres" {
		roots, err := aiSQLRoots(statement)
		if err != nil || len(roots) != 1 {
			return false
		}
		actualReturning, err := postgresReturning(statement)
		if err != nil || actualReturning != returning {
			return false
		}
		if roots[0]["SelectStmt"] != nil || roots[0]["VariableShowStmt"] != nil {
			return true
		}
		return returning && (roots[0]["InsertStmt"] != nil || roots[0]["UpdateStmt"] != nil || roots[0]["DeleteStmt"] != nil || roots[0]["MergeStmt"] != nil)
	}
	return !returning && jdbcSelectSQL(engine, statement)
}

func (s *Service) PrepareResultRead(ctx context.Context, actor *auth.User, token string, execution idgen.ID, index int, action string) (Execution, error) {
	status, err := s.Status(ctx, actor, token, execution)
	if err != nil {
		return Execution{}, err
	}
	if status.Status != "succeeded" || status.Result == nil {
		return Execution{}, ErrConflict
	}
	s.mu.Lock()
	source, cached := s.results[execution]
	used := source.readBy[index] != 0
	s.mu.Unlock()
	if !cached || used || !time.Now().Before(source.expires) {
		return Execution{}, ErrConflict
	}
	part, ok := resultStatement(*status.Result, index)
	if !ok || !part.RereadAvailable || part.StatementSQL == "" {
		return Execution{}, ErrConflict
	}
	read := &preparedResultRead{Execution: execution, Statement: index, Action: action, Limit: 100, Page: 1, Returning: part.Returning}
	read.RequiresConfirmation = part.RereadRequiresConfirmation
	switch action {
	case "next":
		if !part.CanFetchMore || len(part.Rows) == 0 || int64(part.ReadOffset) > math.MaxInt64-int64(len(part.Rows)) || part.CursorPage >= math.MaxInt64 {
			return Execution{}, ErrConflict
		}
		read.Offset = part.ReadOffset + idgen.Long(len(part.Rows))
		read.Page = part.CursorPage + 1
	case "all":
		read.Limit = MaxRows
	case "refresh":
	default:
		return Execution{}, ErrInvalid
	}
	c, err := s.connection(ctx, actor, status.ConnectionID, true)
	if err != nil {
		return Execution{}, err
	}
	if c.JDBCDriverID == "" || !resultReadStatementSupported(c.Engine, part.StatementSQL, part.Returning) {
		return Execution{}, ErrQueryCapability
	}
	var version idgen.Long
	var encrypted []byte
	if err := s.db.QueryRowContext(ctx, "SELECT connection_version,sql_ciphertext FROM database_executions WHERE id=$1", execution).Scan(&version, &encrypted); err != nil {
		return Execution{}, err
	}
	if c.Version != version {
		return Execution{}, ErrConflict
	}
	plain, err := s.vault.Open("database-sql:"+fmt.Sprint(execution), encrypted)
	if err != nil {
		return Execution{}, err
	}
	defer clear(plain)
	var original preparedSQL
	if json.Unmarshal(plain, &original) != nil {
		return Execution{}, ErrInvalid
	}
	if original.TransactionID != 0 {
		item, err := s.transaction(actor, token, original.TransactionID)
		if err != nil {
			return Execution{}, err
		}
		item.mu.Lock()
		read.TransactionRevision = item.view.Revision
		active := item.view.State == "active"
		item.mu.Unlock()
		if !active {
			return Execution{}, ErrConflict
		}
	}
	return s.prepareSQL(ctx, actor, token, c.ID, part.StatementSQL, false, original.TransactionID, original.TimeoutMS, read)
}

// A source result can authorize at most one new read execution. Reserve before
// dispatch and never release on an uncertain outcome. Duplicate confirmations
// also retain the existing durable prepared -> running CAS.
func (s *Service) reserveResultReadLocked(execution idgen.ID, payload preparedSQL) error {
	read := payload.ResultRead
	if read == nil {
		return nil
	}
	source, ok := s.results[read.Execution]
	if !ok || source.status != "succeeded" || !time.Now().Before(source.expires) || source.readBy[read.Statement] != 0 {
		return ErrConflict
	}
	part, ok := resultStatement(source.result, read.Statement)
	if !ok || !part.RereadAvailable || part.StatementSQL != payload.SQL || part.Returning != read.Returning || part.RereadRequiresConfirmation != read.RequiresConfirmation || source.result.TransactionID != payload.TransactionID {
		return ErrConflict
	}
	if source.readBy == nil {
		source.readBy = make(map[int]idgen.ID)
	}
	source.readBy[read.Statement] = execution
	s.results[read.Execution] = source
	return nil
}
