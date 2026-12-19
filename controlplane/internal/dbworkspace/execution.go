package dbworkspace

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type Execution struct {
	UnfilteredWrite      bool               `json:"unfiltered_write,omitempty"`
	Reexecution          *ResultReexecution `json:"reexecution,omitempty"`
	RequiresConfirmation bool               `json:"requires_confirmation"`
	ID                   idgen.ID           `json:"id"`
	ConnectionID         idgen.ID           `json:"connection_id"`
	Status               string             `json:"status"`
	Digest               string             `json:"digest"`
	ExpiresAt            time.Time          `json:"expires_at"`
	Result               *Result            `json:"result,omitempty"`
}

type Result struct {
	Grid          *GridPage `json:"grid,omitempty"`
	gridRevision  idgen.Long
	gridEpoch     uint64
	nativeOrigins []jdbcworker.Column
	InsertTarget  *InsertTarget `json:"insert_target,omitempty"`

	Returning                  bool        `json:"returning,omitempty"`
	RereadAvailable            bool        `json:"reread_available,omitempty"`
	RereadRequiresConfirmation bool        `json:"reread_requires_confirmation,omitempty"`
	Reexecuted                 bool        `json:"reexecuted,omitempty"`
	ReadOffset                 idgen.Long  `json:"read_offset,omitempty"`
	ReadLimit                  int         `json:"read_limit,omitempty"`
	ReadExecutionID            idgen.ID    `json:"read_execution_id,omitempty"`
	ReadStatementIndex         int         `json:"read_statement_index,omitempty"`
	CursorID                   idgen.ID    `json:"cursor_id,omitempty"`
	CursorExecutionID          idgen.ID    `json:"cursor_execution_id,omitempty"`
	CursorPage                 idgen.Long  `json:"cursor_page,omitempty"`
	CanFetchMore               bool        `json:"can_fetch_more,omitempty"`
	Paged                      bool        `json:"paged,omitempty"`
	UpdateCountReported        bool        `json:"update_count_reported,omitempty"`
	ServerVersion              string      `json:"server_version,omitempty"`
	TransactionID              idgen.ID    `json:"transaction_id,omitempty"`
	TransactionState           string      `json:"transaction_state,omitempty"`
	StatementLabel             string      `json:"statement_label,omitempty"`
	StatementSQL               string      `json:"statement_sql,omitempty"`
	StatementCount             int         `json:"statement_count"`
	UpdatedRows                string      `json:"updated_rows"`
	StartedAt                  string      `json:"started_at,omitempty"`
	FinishedAt                 string      `json:"finished_at,omitempty"`
	StatementIndex             int         `json:"statement_index,omitempty"`
	ColumnComments             []string    `json:"column_comments,omitempty"`
	CommandTag                 string      `json:"command_tag,omitempty"`
	ResultSets                 []Result    `json:"result_sets,omitempty"`
	ErrorSeverity              string      `json:"error_severity,omitempty"`
	ErrorMessage               string      `json:"error_message,omitempty"`
	ErrorDetail                string      `json:"error_detail,omitempty"`
	ErrorHint                  string      `json:"error_hint,omitempty"`
	ErrorCode                  string      `json:"error_code,omitempty"`
	ErrorPosition              int         `json:"error_position,omitempty"`
	Columns                    []string    `json:"columns"`
	Rows                       [][]*string `json:"rows"`
	Affected                   idgen.Long  `json:"affected"`
	Truncated                  bool        `json:"truncated"`
	ElapsedMS                  int         `json:"elapsed_ms"`
	Message                    string      `json:"message"`
}

type preparedSQL struct {
	GuardedQuery  bool                `json:"guarded_query,omitempty"`
	ResultRead    *preparedResultRead `json:"result_read,omitempty"`
	TimeoutMS     int                 `json:"timeout_ms,omitempty"`
	TransactionID idgen.ID            `json:"transaction_id,omitempty"`
	ReadOnly      bool                `json:"read_only"`
	SQL           string              `json:"sql"`
	Command       bool                `json:"command"`
}

const resultCacheTTL = 10 * time.Minute

type cachedResult struct {
	readBy  map[int]idgen.ID
	status  string
	result  Result
	expires time.Time
}

// Prepare stores an encrypted, immutable payload; confirmation cannot substitute
// different SQL, credentials, targets, or result mode after this point.
func (s *Service) Prepare(ctx context.Context, actor *auth.User, token string, id idgen.ID, statement string, command bool) (Execution, error) {
	return s.PrepareInTransaction(ctx, actor, token, id, statement, command, 0)
}

func (s *Service) PrepareInTransaction(ctx context.Context, actor *auth.User, token string, id idgen.ID, statement string, command bool, transactionID idgen.ID) (Execution, error) {
	return s.PrepareWithTimeout(ctx, actor, token, id, statement, command, transactionID, 0)
}

// Script segments can only reduce the existing execution deadline. The bound
// is sealed with the SQL and cannot be expanded at confirmation time.
func (s *Service) PrepareWithTimeout(ctx context.Context, actor *auth.User, token string, id idgen.ID, statement string, command bool, transactionID idgen.ID, timeoutMS int) (Execution, error) {
	return s.prepareSQL(ctx, actor, token, id, statement, command, transactionID, timeoutMS, nil)
}

func (s *Service) prepareSQL(ctx context.Context, actor *auth.User, token string, id idgen.ID, statement string, command bool, transactionID idgen.ID, timeoutMS int, read *preparedResultRead) (Execution, error) {
	if timeoutMS < 0 || timeoutMS > int(QueryTimeout.Milliseconds()) {
		return Execution{}, ErrInvalid
	}
	if strings.TrimSpace(statement) == "" || len(statement) > 64*1024 || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return Execution{}, ErrInvalid
	}
	c, err := s.connection(ctx, actor, id, false)
	if err != nil {
		return Execution{}, err
	}
	sessionHash := secrets.Hash(token)
	guarded := c.Access == authz.DatabaseReadOnly
	if token == "" || !s.valid(ctx, actor, id, c.Version, sessionHash, !guarded) {
		return Execution{}, authz.ErrDenied
	}
	if guarded {
		if transactionID != 0 || command || read != nil {
			return Execution{}, authz.ErrDenied
		}
		if _, err := planReadOnlyBatch(c, statement); err != nil {
			return Execution{}, err
		}
		return s.storePreparedSQL(ctx, actor, c, sessionHash, preparedSQL{
			GuardedQuery: true, ReadOnly: true, SQL: statement, TimeoutMS: timeoutMS,
		}, false, false)
	}
	if c.Engine == "postgres" {
		if err := postgresWorkspaceAdmission(c, statement); err != nil {
			return Execution{}, err
		}
	}
	if c.Engine != "postgres" && !isMySQL(c.Engine) && c.Engine != "oracle" && transactionID != 0 {
		return Execution{}, ErrTransactionControl
	}
	release := func() {}
	if transactionID != 0 {
		item, err := s.transaction(actor, token, transactionID)
		if err != nil {
			return Execution{}, err
		}
		if !item.op.TryLock() {
			return Execution{}, ErrBusy
		}
		defer item.op.Unlock()
		if err := item.checkExecution(c); err != nil {
			return Execution{}, err
		}
		if c.Engine == "postgres" && transactionControlSQL(statement) && !plainControl(statement, "begin") {
			return Execution{}, ErrTransactionControl
		}
	} else {
		release, err = s.slot(ctx)
		if err != nil {
			return Execution{}, err
		}
	}
	if c.Engine == "postgres" && transactionID == 0 && plainControl(statement, "begin") {
		release()
		return Execution{}, ErrTransactionControl
	}
	var statements []string
	var ordinaryDML, unfilteredWrite bool
	nativeEmptyEnd := false
	if c.Engine == "postgres" {
		statements = readOnlyStatements(statement)
		if len(statements) == 0 {
			ordinaryDML, unfilteredWrite = postgresWritePrompt(statement)
		}
	}
	if isMySQL(c.Engine) {
		parts, err := mysqlStatements(statement)
		if err != nil {
			release()
			return Execution{}, err
		}
		statements = nil
		nativeEmptyEnd = transactionID == 0 && mysqlEmptyEnd(parts) != ""
		allRead := true
		ordinaryDML = true
		for _, part := range parts {
			if mysqlControl(part) && !nativeEmptyEnd && !(transactionID != 0 && len(parts) == 1 && mysqlPlainBegin(part)) {
				release()
				return Execution{}, ErrTransactionControl
			}
			read := mysqlReadOnly(part, false)
			allRead = allRead && read
			write, unfiltered := mysqlWritePrompt(part)
			ordinaryDML = ordinaryDML && (read || write)
			unfilteredWrite = unfilteredWrite || unfiltered
		}
		// Manual RW follows the existing human Workspace contract: syntax
		// classifies confirmation, not a read-only/effect sandbox. AI query
		// uses its separate locked-object and native READ ONLY boundary.
		if allRead {
			statements = []string{statement}
		}
	}
	if c.Engine == "oracle" {
		parts, err := oracleStatements(statement)
		if err != nil {
			release()
			return Execution{}, err
		}
		nativeEmptyEnd = transactionID == 0 && oracleEmptyEnd(parts) != ""
		ordinaryDML = true
		for _, part := range parts {
			ordinaryDML = ordinaryDML && part.ordinaryDML
			unfilteredWrite = unfilteredWrite || part.unfilteredWrite
			if part.Denied && !nativeEmptyEnd {
				release()
				return Execution{}, ErrQueryCapability
			}
		}
	}
	release()
	if len(statements) > MaxReadStatements || c.Engine == "postgres" && len(batchStatements(statement)) > MaxReadStatements {
		return Execution{}, ErrInvalid
	}
	readOnly := len(statements) > 0
	if c.Engine == "postgres" && c.JDBCDriverID != "" {
		if returning, _ := postgresReturning(statement); returning {
			readOnly = false
		}
	}
	payload := preparedSQL{SQL: statement, Command: command, ReadOnly: readOnly, TransactionID: transactionID, TimeoutMS: timeoutMS, ResultRead: read}
	control := nativeEmptyEnd || c.Engine == "postgres" && (plainControl(statement, "begin") || (transactionID == 0 && (plainControl(statement, "commit") || plainControl(statement, "rollback"))))
	return s.storePreparedSQL(ctx, actor, c, sessionHash, payload, !readOnly && !ordinaryDML && !control, unfilteredWrite)
}

func (s *Service) storePreparedSQL(ctx context.Context, actor *auth.User, c Connection, sessionHash string, input preparedSQL, confirmation, unfilteredWrite bool) (Execution, error) {
	payload, _ := json.Marshal(input)
	defer clear(payload)
	digest := sha256.Sum256(payload)
	e := Execution{UnfilteredWrite: unfilteredWrite, RequiresConfirmation: confirmation, ID: s.ids.NewID(), ConnectionID: c.ID, Status: "prepared", Digest: hex.EncodeToString(digest[:])}
	if read := input.ResultRead; read != nil {
		e.Reexecution = &ResultReexecution{SQL: input.SQL, Action: read.Action, Returning: read.Returning, Manual: input.TransactionID != 0}
		if read.Returning || read.RequiresConfirmation {
			e.RequiresConfirmation = true
		}
	}
	encrypted := s.vault.Seal("database-sql:"+fmt.Sprint(e.ID), payload)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Execution{}, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `INSERT INTO database_executions
        (id,connection_id,user_id,session_hash,connection_version,sql_ciphertext,sql_sha256,guarded_query)
        VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING expires_at`,
		e.ID, c.ID, actor.ID, sessionHash, c.Version, encrypted, e.Digest, input.GuardedQuery).Scan(&e.ExpiresAt)
	if err != nil {
		return Execution{}, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "database.sql.prepared", fmt.Sprint(c.ID), executionAudit(actor, c, "requested", e.ID, input.TransactionID)); err != nil {
		return Execution{}, err
	}
	return e, tx.Commit()
}

func (s *Service) valid(ctx context.Context, actor *auth.User, id idgen.ID, version idgen.Long, sessionHash string, execute bool) bool {
	if err := s.authorize(ctx, actor, id, execute); err != nil {
		return false
	}
	var valid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions s CROSS JOIN database_connections c
        WHERE s.id=$1 AND s.user_id=$2 AND s.revoked_at IS NULL AND s.expires_at>now()
        AND c.id=$3 AND c.version=$4 AND NOT c.archived)`, sessionHash, actor.ID, id, version).Scan(&valid)
	return err == nil && valid
}

func (s *Service) Run(ctx context.Context, actor *auth.User, token string, execution idgen.ID, digest string) error {
	if !s.Enabled() || actor == nil || actor.ID <= 0 || token == "" {
		return authz.ErrDenied
	}
	var id idgen.ID
	var version idgen.Long
	var encrypted []byte
	var guarded bool
	var storedDigest string
	var expires time.Time
	err := s.db.QueryRowContext(ctx, `SELECT connection_id,connection_version,sql_ciphertext,sql_sha256,expires_at,guarded_query
        FROM database_executions WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND status='prepared'`,
		execution, actor.ID, secrets.Hash(token)).Scan(&id, &version, &encrypted, &storedDigest, &expires, &guarded)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if digest != storedDigest || !time.Now().Before(expires) {
		return ErrConflict
	}
	c, err := s.connection(ctx, actor, id, !guarded)
	if err != nil {
		return err
	}
	if c.Version != version {
		return ErrConflict
	}
	if !s.valid(ctx, actor, id, version, secrets.Hash(token), !guarded) {
		return authz.ErrDenied
	}

	plain, err := s.vault.Open("database-sql:"+fmt.Sprint(execution), encrypted)
	if err != nil {
		return err
	}
	defer clear(plain)
	var payload preparedSQL
	if json.Unmarshal(plain, &payload) != nil || payload.GuardedQuery != guarded {
		return ErrInvalid
	}
	var readOnlyPlan SQLPlan
	if guarded {
		readOnlyPlan, err = planReadOnlyBatch(c, payload.SQL)
		if err != nil {
			return err
		}
	} else if c.Engine == "postgres" {
		if err := postgresWorkspaceAdmission(c, payload.SQL); err != nil {
			return err
		}
	}
	if err := s.checkGateway(ctx, c); err != nil {
		return err
	}
	release := func() {}
	if payload.TransactionID != 0 {
		item, err := s.transaction(actor, token, payload.TransactionID)
		if err != nil {
			return err
		}
		if err := item.checkExecution(c); err != nil {
			return err
		}
	} else {
		release, err = s.slot(ctx)
		if err != nil {
			return err
		}
	}
	timeout := QueryTimeout
	if payload.TimeoutMS > 0 && time.Duration(payload.TimeoutMS)*time.Millisecond < timeout {
		timeout = time.Duration(payload.TimeoutMS) * time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(context.Background(), timeout)
	s.mu.Lock()
	count := s.userDatabaseUsageLocked(actor.ID)
	if payload.TransactionID != 0 {
		count = 0
		for _, item := range s.active {
			if item.user == actor.ID {
				count++
			}
		}
	}
	if count >= 2 {
		s.mu.Unlock()
		cancel()
		release()
		return ErrBusy
	}
	if _, exists := s.active[execution]; exists {
		s.mu.Unlock()
		cancel()
		release()
		return ErrConflict
	}
	if err := s.reserveResultReadLocked(execution, payload); err != nil {
		s.mu.Unlock()
		cancel()
		release()
		return err
	}
	s.active[execution] = running{user: actor.ID, cancel: cancel, transaction: payload.TransactionID}
	s.mu.Unlock()
	abandon := func() {
		cancel()
		release()
		s.mu.Lock()
		delete(s.active, execution)
		s.mu.Unlock()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		abandon()
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE database_executions SET status='running',dispatched_at=now()
        WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND status='prepared' AND expires_at>now()`,
		execution, actor.ID, secrets.Hash(token))
	if err != nil {
		abandon()
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		abandon()
		return ErrConflict
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "database.sql.dispatched", fmt.Sprint(id), executionAudit(actor, c, "dispatched", execution, payload.TransactionID)); err != nil {
		abandon()
		return err
	}
	if err := tx.Commit(); err != nil {
		abandon()
		return err
	}
	// No retries. Replayed confirmation observes the consumed durable record.
	go func() {
		defer abandon()
		s.execute(runCtx, actor, secrets.Hash(token), execution, c, payload, readOnlyPlan)
	}()
	return nil
}

// Only use this before dispatch. Once a statement or commit has reached the
// driver, an interruption must retain its original outcome semantics.
func (r *Result) admissionFailure(err error) string {
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		r.ErrorCode = "agent_updating"
		r.Message = agentapi.ErrAgentUpdating.Error()
		return "failed"
	}
	r.Message = "连接准备失败，SQL 未派发。"
	return "expired"
}

func (s *Service) execute(ctx context.Context, actor *auth.User, sessionHash string, execution idgen.ID, c Connection, payload preparedSQL, readOnlyPlan SQLPlan) {
	started := time.Now()
	statementCount := 0
	result := Result{Columns: []string{}, Rows: [][]*string{}}
	status := "unknown"
	defer func() {
		finished := time.Now()
		result.ElapsedMS = int(finished.Sub(started).Milliseconds())
		result.StartedAt = started.UTC().Format(time.RFC3339Nano)
		result.FinishedAt = finished.UTC().Format(time.RFC3339Nano)
		result.StatementCount = statementCount
		result.TransactionID = payload.TransactionID
		result.UpdatedRows = reportedUpdatedRows(result)
		if payload.TransactionID != 0 && status == "succeeded" {
			result.Message = "语句已执行，事务尚未提交。"
			if isMySQL(c.Engine) {
				result.Message = "语句已执行，已返回原生事务状态。"
			} else if c.Engine == "oracle" {
				result.Message = "语句已执行。"
			}
		}
		if status == "unknown" {
			switch {
			case payload.GuardedQuery:
				result.Message = "请刷新状态查看查询结果。"
			case result.TransactionState == "rolled_back":
				result.Message = "执行出错，事务已回滚，后续语句未执行。"
			default:
				result.Message = "更改可能已生效。重新执行前请核对数据。"
			}
		}
		s.finish(actor, c, execution, status, result)
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !s.valid(ctx, actor, c.ID, c.Version, sessionHash, !payload.GuardedQuery) {
		result.Message = "执行前权限或连接已变化，未派发。"
		status = "expired"
		return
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
				valid := s.valid(checkCtx, actor, c.ID, c.Version, sessionHash, !payload.GuardedQuery)
				stop()
				if !valid {
					cancel()
					return
				}
			}
		}
	}()
	if payload.GuardedQuery {
		c.sessionHash = sessionHash
		check := func(ctx context.Context) error {
			if !s.valid(ctx, actor, c.ID, c.Version, sessionHash, false) {
				return authz.ErrDenied
			}
			return nil
		}
		var err error
		result, statementCount, err = s.executeReadOnlyBatch(ctx, c, readOnlyPlan, check)
		switch {
		case errors.Is(err, agentapi.ErrAgentUpdating):
			status = result.admissionFailure(err)
		case err == nil:
			status = "succeeded"
			result.Message = "数据库已返回成功。"
		case ctx.Err() == nil:
			status = "failed"
			result.Message = "只读查询未完成，后续语句未执行。"
		default:
			status = "unknown"
		}
		return
	}
	if payload.TransactionID != 0 {
		status = s.executeInTransaction(ctx, actor, sessionHash, execution, c, payload, &result, &statementCount)
		return
	}
	if c.JDBCDriverID != "" {
		c.sessionHash, c.executeAccess = sessionHash, true
		if c.Engine == "postgres" {
			status = s.executePostgresJDBCAutomatic(ctx, c, execution, payload, &result, &statementCount)
		} else {
			status = s.executeJDBCAutomatic(ctx, c, execution, payload, &result, &statementCount)
		}
		if status == "succeeded" {
			result.Message = "已按自动提交模式执行。"
		}
		return
	}
	db, err := s.open(ctx, c)
	if err != nil {
		status = result.admissionFailure(err)
		return
	}
	defer db.Close()
	if !s.valid(ctx, actor, c.ID, c.Version, sessionHash, true) {
		status = "expired"
		result.Message = "执行前权限或连接已变化，未派发。"
		return
	}
	if isMySQL(c.Engine) {
		statementCount, err = executeMySQLAutomatic(ctx, db, c.Engine, payload, &result)
		if statementCount == 0 && errors.Is(err, agentapi.ErrAgentUpdating) {
			status = result.admissionFailure(err)
			return
		}
		if err != nil {
			safeError(&result, err)
			return
		}
		status = "succeeded"
		result.Message = "数据库已返回成功。"
		return
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			status = result.admissionFailure(err)
			return
		}
		safeError(&result, err)
		return
	}
	defer conn.Close()
	if payload.ReadOnly {
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			safeError(&result, err)
			return
		}
		defer tx.Rollback()
		statements := readOnlyStatements(payload.SQL)
		if len(statements) == 0 || len(statements) > MaxReadStatements {
			return
		}
		if err := executeStatements(ctx, conn, tx, statements, &result, &statementCount); err != nil {
			return
		}
	} else {
		statements := batchStatements(payload.SQL)
		if len(statements) > 1 {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				safeError(&result, err)
				return
			}
			defer tx.Rollback()
			if err := executeStatements(ctx, conn, tx, statements, &result, &statementCount); err != nil {
				result.TransactionState = "unknown"
				if tx.Rollback() == nil {
					result.TransactionState = "rolled_back"
				}
				return
			}
			if err := tx.Commit(); err != nil {
				safeError(&result, err)
				result.TransactionState = "unknown"
				return
			}
			result.TransactionState = "committed"
		} else {
			statementCount++
			result, err = queryResult(ctx, conn, conn, payload.SQL, &resultBudget{rows: MaxRows, bytes: MaxBytes})
			if err == nil && result.TransactionState != "committed" {
				result.TransactionState = "unknown"
				return
			}
		}
		if err != nil {
			safeError(&result, err)
			return
		}
	}
	status = "succeeded"
	result.Message = "数据库已返回成功。"
}

// Each statement completes before the next starts on the same pinned connection.
// A failed statement gets its own result; no later result is invented.
func executeStatements(ctx context.Context, conn *sql.Conn, tx *sql.Tx, statements []string, result *Result, count *int) error {
	return executeStatementsWithBinding(ctx, conn, tx, statements, result, count, false)
}

func executeStatementsWithBinding(ctx context.Context, conn *sql.Conn, tx *sql.Tx, statements []string, result *Result, count *int, bound bool) error {
	defer func() { result.UpdatedRows = reportedUpdatedRows(*result) }()
	for _, statement := range statements {
		if err := postgresPinnedAdmission(conn, statement); err != nil {
			return err
		}
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	var queryer resultQueryer = conn
	if tx != nil {
		queryer = tx
	}
	for index, statement := range statements {
		*count = *count + 1
		part, err := queryResultWithBinding(ctx, conn, queryer, statement, &budget, bound)
		part.StatementIndex = index + 1
		part.UpdatedRows = reportedUpdatedRows(part)
		if err != nil {
			safeError(&part, err)
			part.Message = "此语句未完成，后续语句未执行。"
		}
		if len(statements) == 1 {
			*result = part
		} else {
			result.ResultSets = append(result.ResultSets, part)
			result.Truncated = result.Truncated || part.Truncated
		}
		if err != nil {
			safeError(result, err)
			return err
		}
	}
	return nil
}

type resultRows interface {
	Columns() ([]string, error)
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}

type resultBudget struct {
	rows  int
	bytes int
}

func collect(rows resultRows) (Result, error) {
	return collectBounded(rows, &resultBudget{rows: MaxRows, bytes: MaxBytes})
}

func collectBounded(rows resultRows, budget *resultBudget) (Result, error) {
	defer rows.Close()
	result := Result{Rows: [][]*string{}}
	columns, err := rows.Columns()
	if err != nil {
		return result, err
	}
	result.Columns = columns
	header, _ := json.Marshal(columns)
	if len(header) > budget.bytes {
		result.Columns = []string{}
		result.Truncated = true
		return result, nil
	}
	budget.bytes -= len(header)
	for rows.Next() {
		if budget.rows <= 0 {
			result.Truncated = true
			break
		}
		values := make([]sql.RawBytes, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return result, err
		}
		row := make([]*string, len(columns))
		for i, value := range values {
			if value == nil {
				continue
			}
			if len(value) > MaxCellBytes {
				value = value[:MaxCellBytes]
				result.Truncated = true
			}
			if !utf8.Valid(value) {
				result.Truncated = true
			}
			cell := strings.ToValidUTF8(string(value), "�")
			if len(cell) > MaxCellBytes {
				cell = cell[:MaxCellBytes]
				for !utf8.ValidString(cell) {
					cell = cell[:len(cell)-1]
				}
				result.Truncated = true
			}
			row[i] = &cell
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
	if err := rows.Err(); err != nil {
		return result, err
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	return result, nil
}

func (s *Service) finish(actor *auth.User, c Connection, id idgen.ID, status string, result Result) {
	if status == "succeeded" {
		budget := resultBudget{bytes: 64 * 1024}
		attachNative := func(part *Result) {
			if len(part.nativeOrigins) > 0 {
				if isMySQL(c.Engine) {
					for i := range part.nativeOrigins {
						if part.nativeOrigins[i].SourceSchema == "" {
							// USE is disallowed in these workspace sessions.
							part.nativeOrigins[i].SourceSchema = c.Database
						}
					}
				}
				attachInsertTarget(part, c.Engine, part.StatementSQL, part.nativeOrigins, &budget)
				part.nativeOrigins = nil
			}
		}
		attachNative(&result)
		if len(result.ResultSets) == 0 {
			s.attachGrid(&result, c, id, result.TransactionID, result.gridRevision, result.gridEpoch)
		}
		for index := range result.ResultSets {
			attachNative(&result.ResultSets[index])
			if len(result.ResultSets) == 1 {
				s.attachGrid(&result.ResultSets[index], c, id, result.TransactionID, result.gridRevision, result.gridEpoch)
			}
		}
	}
	attachResultReads(&result, id, status == "succeeded")
	// Publish bounded rows before the durable final state. Status only serves
	// this cache when its state matches the durable record.
	s.cacheResult(id, status, result)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	summary := resultSummary(result)
	encoded, _ := json.Marshal(summary)
	tx, err := s.db.BeginTx(ctx, nil)
	if err == nil {
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `UPDATE database_executions SET status=$2,finished_at=now(),result_summary=$3 WHERE id=$1 AND status='running'`, id, status, string(encoded))
		if err == nil {
			outcome := "unknown"
			if status == "succeeded" {
				outcome = "succeeded"
			} else if status == "expired" {
				outcome = "denied"
			} else if status == "failed" {
				outcome = "failed"
			}
			detail := executionAudit(actor, c, outcome, id, result.TransactionID)
			if status == "failed" && result.ErrorCode == "agent_updating" {
				detail.Outcome, detail.ReasonCode = "denied", "agent_updating"
			}
			err = s.audit.AuditEventInTx(ctx, tx, actor.Username, "database.sql."+status, fmt.Sprint(id), detail)
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		// Preserve running as an uncertain durable outcome; never report success.
		log.Printf("[database] result persistence failed execution_id=%d", id)
		s.mu.Lock()
		delete(s.results, id)
		s.mu.Unlock()
		return
	}
}

func (s *Service) cacheResult(id idgen.ID, status string, result Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, item := range s.results {
		if time.Now().After(item.expires) {
			delete(s.results, key)
		}
	}
	// Rows remain ephemeral and bounded; durable records contain summary only.
	if len(s.results) >= 32 {
		var oldest idgen.ID
		var expires time.Time
		for key, item := range s.results {
			if oldest == 0 || item.expires.Before(expires) {
				oldest, expires = key, item.expires
			}
		}
		delete(s.results, oldest)
	}
	s.results[id] = cachedResult{status: status, result: result, expires: time.Now().Add(resultCacheTTL)}
}

func (s *Service) Status(ctx context.Context, actor *auth.User, token string, id idgen.ID) (Execution, error) {
	if !s.Enabled() {
		return Execution{}, ErrUnavailable
	}
	var e Execution
	var summary []byte
	var guarded bool
	if actor == nil || actor.ID <= 0 || token == "" {
		return e, authz.ErrDenied
	}
	err := s.db.QueryRowContext(ctx, `SELECT id,connection_id,status,sql_sha256,expires_at,result_summary,guarded_query FROM database_executions
        WHERE id=$1 AND user_id=$2 AND session_hash=$3`, id, actor.ID, secrets.Hash(token)).Scan(
		&e.ID, &e.ConnectionID, &e.Status, &e.Digest, &e.ExpiresAt, &summary, &guarded)
	if errors.Is(err, sql.ErrNoRows) {
		return e, authz.ErrNotFound
	}
	if err != nil {
		return e, err
	}
	if err := s.authorize(ctx, actor, e.ConnectionID, !guarded); err != nil {
		return Execution{}, err
	}
	if e.Status == "running" {
		s.mu.Lock()
		_, active := s.active[id]
		s.mu.Unlock()
		if !active {
			// The worker can finish between the first SELECT and this check.
			// Re-read the committed record before interpreting a missing worker
			// as an interrupted execution from a previous process.
			if err := s.db.QueryRowContext(ctx, "SELECT status,result_summary FROM database_executions WHERE id=$1", id).Scan(&e.Status, &summary); err != nil {
				return Execution{}, err
			}
			if e.Status == "running" {
				e.Status = "unknown"
			}
		}
	}
	if e.Status == "prepared" && time.Now().After(e.ExpiresAt) {
		e.Status = "expired"
	}
	if len(summary) > 0 {
		var result Result
		if json.Unmarshal(summary, &result) == nil {
			result = resultSummary(result)
			e.Result = &result
		}
	}
	s.mu.Lock()
	if item, ok := s.results[id]; ok && item.status == e.Status && time.Now().Before(item.expires) {
		copy := item.result
		if item.readBy[copy.ReadStatementIndex] != 0 {
			copy.RereadAvailable, copy.CanFetchMore = false, false
		}
		if len(item.readBy) > 0 {
			copy.ResultSets = append([]Result(nil), copy.ResultSets...)
			for index := range copy.ResultSets {
				if item.readBy[index+1] != 0 {
					copy.ResultSets[index].RereadAvailable, copy.ResultSets[index].CanFetchMore = false, false
				}
			}
		}
		e.Result = &copy
	}
	s.mu.Unlock()
	if e.Result != nil && e.Result.TransactionID != 0 {
		s.mu.Lock()
		item := s.transactions[e.Result.TransactionID]
		s.mu.Unlock()
		e.Result.TransactionState = "unknown"
		if item != nil && item.actor.ID == actor.ID && item.sessionHash == secrets.Hash(token) {
			item.mu.Lock()
			e.Result.TransactionState = item.view.State
			if isMySQL(item.connection.Engine) || item.connection.Engine == "oracle" {
				e.Result.TransactionState = item.view.NativeState
				if item.view.Outcome == "commit_acknowledged" || item.view.Outcome == "rollback_acknowledged" {
					e.Result.TransactionState = item.view.Outcome
				}
			}
			item.mu.Unlock()
		}
	}
	return e, nil
}

func (s *Service) Cancel(ctx context.Context, actor *auth.User, token string, id idgen.ID) error {
	status, err := s.Status(ctx, actor, token, id)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE database_executions SET status='expired',finished_at=now() WHERE id=$1 AND status='prepared'", id); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "database.sql.cancel_requested", fmt.Sprint(id), executionAudit(actor, Connection{ID: status.ConnectionID}, "requested", id, 0)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if item, ok := s.active[id]; ok && item.user == actor.ID {
		item.cancel()
	}
	return nil
}

// Database diagnostics are visible only through the execution owner's result
// cache. Never persist them or expose arbitrary driver/connection error strings.
func safeError(result *Result, err error) {
	mysqlError(result, err)
	jdbcOracleError(result, err)
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		result.ErrorSeverity = boundedDiagnostic(pg.Severity)
		result.ErrorCode = pg.Code
		result.ErrorPosition = int(pg.Position)
		result.ErrorMessage = boundedDiagnostic(pg.Message)
		result.ErrorDetail = boundedDiagnostic(pg.Detail)
		result.ErrorHint = boundedDiagnostic(pg.Hint)
	}
}

func boundedDiagnostic(value string) string {
	value = strings.ToValidUTF8(value, "�")
	if len(value) > MaxCellBytes {
		value = value[:MaxCellBytes]
		for !utf8.ValidString(value) {
			value = value[:len(value)-1]
		}
	}
	return value
}

func resultSummary(result Result) Result {
	result.CursorID, result.CursorExecutionID, result.CursorPage = 0, 0, 0
	result.ReadExecutionID, result.ReadStatementIndex = 0, 0
	result.ReadOffset, result.ReadLimit = 0, 0
	result.RereadAvailable, result.RereadRequiresConfirmation = false, false
	result.CanFetchMore = false
	result.StatementLabel = ""
	result.StatementSQL = ""
	result.ResultSets = nil
	result.ColumnComments = nil
	result.InsertTarget = nil
	result.Grid = nil
	result.nativeOrigins = nil
	result.Rows = [][]*string{}
	result.Columns = []string{}
	result.ErrorSeverity = ""
	result.ErrorMessage = ""
	result.ErrorDetail = ""
	result.ErrorHint = ""
	return result
}

// Count database-reported DML effects, never SELECT rows or retained grid rows.
// This statistic is not evidence that a transaction committed.
func reportedUpdatedRows(result Result) string {
	if len(result.ResultSets) == 0 {
		if result.UpdateCountReported {
			return fmt.Sprint(result.Affected)
		}
		switch strings.Split(result.CommandTag, " ")[0] {
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			return fmt.Sprint(result.Affected)
		default:
			return "0"
		}
	}
	total := new(big.Int)
	for _, part := range result.ResultSets {
		value, ok := new(big.Int).SetString(reportedUpdatedRows(part), 10)
		if ok {
			total.Add(total, value)
		}
	}
	return total.String()
}

func executionAudit(actor *auth.User, c Connection, outcome string, execution, transaction idgen.ID) auth.AuditDetail {
	detail := connectionAudit(actor, c, outcome)
	detail.ExecutionID, detail.TransactionID = execution, transaction
	return detail
}
