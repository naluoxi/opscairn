package dbworkspace

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

// Each ordinary statement completes with native autocommit enabled. A later
// error cannot roll back already completed statements, DDL or external effects.
// The bounded collector closes its ResultSet/Statement before returning the ACK.
func (s *Service) executeJDBCAutomatic(ctx context.Context, c Connection, execution idgen.ID, payload preparedSQL, result *Result, count *int) (status string) {
	var mysqlParts []ast.StmtNode
	var oracleParts []oracleStatement
	var err error
	emptyEnd, total := "", 0
	switch {
	case isMySQL(c.Engine):
		mysqlParts, err = mysqlStatements(payload.SQL)
		if err != nil {
			return "expired"
		}
		emptyEnd, total = mysqlEmptyEnd(mysqlParts), len(mysqlParts)
		for _, part := range mysqlParts {
			if mysqlControl(part) && emptyEnd == "" || payload.ReadOnly && !mysqlReadOnly(part, true) {
				return "expired"
			}
		}
	case c.Engine == "oracle":
		oracleParts, err = oracleStatements(payload.SQL)
		if err != nil {
			return "expired"
		}
		emptyEnd, total = oracleEmptyEnd(oracleParts), len(oracleParts)
		for _, part := range oracleParts {
			if (part.Denied || part.Control != "") && emptyEnd == "" {
				return "expired"
			}
		}
	default:
		return "expired"
	}

	lifetime, stop := context.WithCancel(context.Background())
	defer stop()
	session, err := s.openJDBCManual(ctx, lifetime, c)
	if err != nil {
		result.Message = "连接准备失败，SQL 未派发。"
		return "expired"
	}
	defer s.closeJDBCAutomatic(c, execution, session)
	readActive := false
	defer func() {
		if readActive {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = session.Execute(cleanup, "ROLLBACK", nil, jdbcworker.Limits{})
			cancel()
		}
		if payload.ReadOnly && status != "succeeded" {
			result.Rows = nil
			for i := range result.ResultSets {
				result.ResultSets[i].Rows = nil
			}
		}
	}()
	var settings mysqlObservedSettings
	if isMySQL(c.Engine) {
		_, err = session.Execute(ctx, "SET SESSION sql_mode='STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION',completion_type=0,autocommit=1", nil, jdbcworker.Limits{})
		if err == nil {
			settings, err = mysqlJDBCSettings(ctx, session)
		}
		if err != nil || !settings.Automatic {
			result.Message = "连接初始化失败，SQL 未派发。"
			return "expired"
		}
		if payload.ReadOnly {
			// Match the existing native GUI read protection without changing the
			// client's autocommit flag or touching a user's manual transaction.
			if _, err := session.Execute(ctx, "START TRANSACTION READ ONLY", nil, jdbcworker.Limits{}); err != nil {
				return "expired"
			}
			readActive = true
		}
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var sets []Result
	truncated := false
	for index := 0; index < total; index++ {
		if !s.valid(ctx, c.actor, c.ID, c.Version, c.sessionHash, true) {
			result.TransactionState = "unknown"
			return "unknown"
		}
		*count = *count + 1
		var part Result
		statement := ""
		if isMySQL(c.Engine) && mysqlSelect(mysqlParts[index]) {
			statement = mysqlParts[index].OriginalText()
		} else if c.Engine == "oracle" && oracleParts[index].Query {
			statement = oracleParts[index].SQL
		}
		if statement != "" {
			limit, offset := 100, idgen.Long(0)
			if payload.ResultRead != nil {
				limit, offset = payload.ResultRead.Limit, payload.ResultRead.Offset
			}
			started := time.Now()
			if isMySQL(c.Engine) {
				part, _, err = mysqlJDBCWindow(ctx, session, c.Engine, c.Database, mysqlParts[index], offset, limit, &budget)
			} else {
				part, _, err = jdbcResultWindow(ctx, session, c.Engine, statement, offset, limit, &budget)
				if err == nil {
					err = addOracleColumnComments(ctx, session, oracleParts[index], &part, &budget)
				}
			}
			part.StatementSQL, part.StatementLabel, part.StatementCount, part.Affected = statement, "SELECT", 1, 0
			part.StartedAt, part.FinishedAt = started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
			part.ElapsedMS = int(time.Since(started).Milliseconds())
			part.RereadAvailable = err == nil && len(part.Columns) > 0
			part.RereadRequiresConfirmation = part.RereadAvailable && (c.Engine == "oracle" || !mysqlReadOnly(mysqlParts[index], false))
			part.Reexecuted = payload.ResultRead != nil
			if payload.ResultRead != nil {
				part.CursorPage = payload.ResultRead.Page
			}
			if isMySQL(c.Engine) {
				part.ServerVersion = settings.ServerVersion
				if err != nil {
					mysqlError(&part, err)
				}
			} else if err != nil {
				jdbcOracleError(&part, err)
			}
		} else if isMySQL(c.Engine) {
			part, err = mysqlJDBCResult(ctx, session, mysqlParts[index], &budget)
			part.ServerVersion = settings.ServerVersion
		} else {
			part, err = oracleJDBCResult(ctx, session, oracleParts[index], &budget)
		}
		if isMySQL(c.Engine) && err == nil && !readActive {
			settings, err = mysqlJDBCSettings(ctx, session)
			if err == nil && !settings.Automatic {
				err = ErrConflict
			}
		}
		if statement != "" && err != nil {
			part.Rows = nil
			part.RereadAvailable, part.CanFetchMore = false, false
		}
		part.StatementIndex = index + 1
		part.TransactionState = "unknown"
		if err == nil && !readActive {
			part.TransactionState = "commit_acknowledged"
			if emptyEnd != "" {
				part.TransactionState = emptyEnd + "_acknowledged"
			}
		}
		truncated = truncated || part.Truncated
		sets = append(sets, part)
		*result = part
		result.ResultSets, result.Truncated = append([]Result(nil), sets...), truncated
		if err != nil {
			return "unknown"
		}
	}
	if readActive {
		// Consume the owned end attempt once, including an uncertain reply.
		readActive = false
		ack, err := session.Execute(ctx, "ROLLBACK", nil, jdbcworker.Limits{})
		if err != nil || !ack.Known || ack.Manual {
			result.TransactionState = "unknown"
			return "unknown"
		}
		result.TransactionState = "rollback_acknowledged"
		for i := range result.ResultSets {
			result.ResultSets[i].TransactionState = "rollback_acknowledged"
		}
	}
	return "succeeded"
}

func (s *Service) closeJDBCAutomatic(c Connection, execution idgen.ID, session *jdbcworker.Session) {
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := session.Close(closeCtx); err != nil {
		log.Printf("[database] JDBC cleanup unconfirmed execution_id=%d", execution)
		auditCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		detail := executionAudit(c.actor, c, "unknown", execution, 0)
		detail.ReasonCode = "cleanup_pending"
		if err := s.audit.AuditEvent(auditCtx, c.actor.Username, "database.sql.cleanup", fmt.Sprint(execution), detail); err != nil {
			log.Printf("[database] JDBC cleanup audit failed execution_id=%d", execution)
		}
	}
}
