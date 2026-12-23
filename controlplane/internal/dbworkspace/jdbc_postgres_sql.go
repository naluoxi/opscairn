package dbworkspace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	pgquery "github.com/pganalyze/pg_query_go/v6"
	"github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"
)

// This application-owned adapter keeps the existing database/sql catalog and
// AI session coordination on one authorized JDBC connection. It is not a pool
// of replaceable connections: even database/sql cannot reopen a lost handle.
type jdbcSQLConnector struct {
	service  *Service
	resource Connection
	lifetime context.Context
	opened   atomic.Bool
}

type jdbcSQLDriver struct{}

func (jdbcSQLDriver) Open(string) (driver.Conn, error) { return nil, ErrInvalid }
func (c *jdbcSQLConnector) Driver() driver.Driver      { return jdbcSQLDriver{} }

func (s *Service) openJDBCSQL(ctx context.Context, c Connection) (*sql.DB, error) {
	if c.Engine != "postgres" && !isMySQL(c.Engine) && c.Engine != "oracle" || !s.jdbcManualEnabled(c) || (c.sessionHash == "" && c.direct == nil) {
		return nil, ErrJDBCAdmission
	}
	db := sql.OpenDB(&jdbcSQLConnector{service: s, resource: c, lifetime: ctx})
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db, nil
}

func (c *jdbcSQLConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if !c.opened.CompareAndSwap(false, true) || c.lifetime.Err() != nil {
		return nil, ErrRemote
	}
	session, err := c.service.openJDBCManual(ctx, c.lifetime, c.resource)
	if err != nil {
		return nil, err
	}
	if isMySQL(c.resource.Engine) {
		conn := &jdbcMySQLConn{session: session}
		// Match the native connector/manual JDBC parser and lifecycle defaults
		// before this new handle becomes an owned query/execution connection.
		if _, err := conn.run(ctx, "SET SESSION sql_mode='STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION',completion_type=0,autocommit=1", nil); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
	if c.resource.Engine == "oracle" {
		return &jdbcOracleConn{jdbcMySQLConn: &jdbcMySQLConn{session: session}}, nil
	}
	conn := &jdbcPostgresConn{session: session, state: 'I'}
	result, err := conn.run(ctx, "SELECT pg_catalog.pg_backend_pid()", nil)
	if err == nil && len(result.Rows) == 1 && len(result.Rows[0]) == 1 {
		conn.pid, err = strconv.ParseUint(string(result.Rows[0][0].Data), 10, 32)
	}
	if err != nil || conn.pid == 0 {
		_ = conn.Close()
		return nil, ErrRemote
	}
	return conn, nil
}

type jdbcPostgresConn struct {
	session *jdbcworker.Session
	state   byte
	pid     uint64
	closed  bool
}

func (c *jdbcPostgresConn) valid() bool {
	select {
	case <-c.session.Done():
		return false
	default:
		return !c.closed && c.state != 0
	}
}

func (c *jdbcPostgresConn) observe(result jdbcworker.Result) {
	switch result.TransactionState {
	case "IDLE":
		c.state = 'I'
	case "OPEN":
		c.state = 'T'
	case "FAILED":
		c.state = 'E'
	default:
		c.state = 0
	}
}

func postgresJDBCError(err error) error {
	var failure *jdbcworker.Failure
	if errors.As(err, &failure) && failure.Result.Known && failure.Result.Code == "jdbc_sql_error" {
		r := failure.Result
		return &pgconn.PgError{Code: r.SQLState, Severity: r.Severity, Message: r.Message, Detail: r.Detail, Hint: r.Hint, Position: r.Position}
	}
	return err
}

func (c *jdbcPostgresConn) run(ctx context.Context, statement string, values []driver.NamedValue) (jdbcworker.Result, error) {
	if !c.valid() {
		return jdbcworker.Result{}, ErrRemote
	}
	query, parameters, err := jdbcPostgresParameters(statement, values, false)
	if err != nil {
		return jdbcworker.Result{}, err
	}
	result, err := c.session.Execute(ctx, query, parameters, jdbcworker.Limits{})
	c.observe(result)
	return result, postgresJDBCError(err)
}

func (c *jdbcPostgresConn) Prepare(string) (driver.Stmt, error) { return nil, ErrQueryCapability }
func (c *jdbcPostgresConn) CheckNamedValue(value *driver.NamedValue) error {
	if converted, ok := value.Value.(driver.Valuer); ok {
		var err error
		value.Value, err = converted.Value()
		return err
	}
	return nil
}

func (c *jdbcPostgresConn) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.session.Close(ctx)
}

func (c *jdbcPostgresConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *jdbcPostgresConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if options.Isolation != driver.IsolationLevel(sql.LevelDefault) || !c.valid() || c.state != 'I' {
		return nil, ErrConflict
	}
	result, err := c.session.Begin(ctx)
	c.observe(result)
	if err != nil {
		return nil, postgresJDBCError(err)
	}
	if options.ReadOnly {
		if _, err := c.run(ctx, "SET TRANSACTION READ ONLY", nil); err != nil {
			return nil, err
		}
	}
	return &jdbcPostgresTx{conn: c}, nil
}

type jdbcPostgresTx struct{ conn *jdbcPostgresConn }

func (tx *jdbcPostgresTx) Commit() error   { return tx.conn.end(true) }
func (tx *jdbcPostgresTx) Rollback() error { return tx.conn.end(false) }

func (c *jdbcPostgresConn) end(commit bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), QueryTimeout)
	defer cancel()
	var result jdbcworker.Result
	var err error
	if commit {
		result, err = c.session.Commit(ctx)
	} else {
		result, err = c.session.Rollback(ctx)
	}
	c.observe(result)
	if err == nil && c.state != 'I' {
		return ErrRemote
	}
	return postgresJDBCError(err)
}

func (c *jdbcPostgresConn) ExecContext(ctx context.Context, statement string, values []driver.NamedValue) (driver.Result, error) {
	if len(values) == 0 {
		switch strings.ToUpper(strings.TrimSpace(statement)) {
		case "BEGIN", "BEGIN READ ONLY":
			_, err := c.BeginTx(ctx, driver.TxOptions{ReadOnly: strings.Contains(strings.ToUpper(statement), "READ ONLY")})
			return driver.RowsAffected(0), err
		case "ROLLBACK", "COMMIT":
			err := c.end(strings.EqualFold(strings.TrimSpace(statement), "COMMIT"))
			return driver.RowsAffected(0), err
		}
	}
	result, err := c.run(ctx, statement, values)
	return driver.RowsAffected(result.Affected), err
}

func (c *jdbcPostgresConn) QueryContext(ctx context.Context, statement string, values []driver.NamedValue) (driver.Rows, error) {
	result, err := c.run(ctx, statement, values)
	if err != nil {
		return nil, err
	}
	// A truncated backend fact is not evidence for permission or object safety.
	if result.MoreRows {
		return nil, ErrQueryCapability
	}
	for _, row := range result.Rows {
		for _, cell := range row {
			if cell.ReadError || cell.Truncated {
				return nil, ErrQueryCapability
			}
		}
	}
	return &jdbcRows{result: result}, nil
}

func (c *jdbcPostgresConn) Ping(ctx context.Context) error {
	_, err := c.run(ctx, "SELECT 1", nil)
	return err
}

type jdbcRows struct {
	result jdbcworker.Result
	index  int
}

func (r *jdbcRows) Columns() []string {
	columns := make([]string, len(r.result.Columns))
	for i, column := range r.result.Columns {
		columns[i] = column.Name
	}
	return columns
}
func (r *jdbcRows) Close() error { return nil }
func (r *jdbcRows) Next(values []driver.Value) error {
	if r.index >= len(r.result.Rows) {
		return io.EOF
	}
	for i, cell := range r.result.Rows[r.index] {
		switch cell.Kind {
		case jdbcworker.Null:
			values[i] = nil
		case jdbcworker.Text:
			values[i] = string(cell.Data)
		case jdbcworker.Binary:
			values[i] = cell.Data
		default:
			return jdbcworker.ErrProtocol
		}
	}
	r.index++
	return nil
}

// PostgreSQL's lexer supplies byte ranges, so literals, quoted identifiers and
// comments are never rewritten. Only backend-supplied arguments are rebound.
func jdbcPostgresParameters(statement string, values []driver.NamedValue, prepared bool) (string, []jdbcworker.Parameter, error) {
	if len(values) == 0 && !prepared {
		return statement, nil, nil
	}
	encoded, err := parser.ScanToProtobuf(statement)
	if err != nil {
		return "", nil, err
	}
	var scan pgquery.ScanResult
	if err := proto.Unmarshal(encoded, &scan); err != nil {
		return "", nil, err
	}
	var output strings.Builder
	var parameters []jdbcworker.Parameter
	position := 0
	for _, token := range scan.Tokens {
		start, end := int(token.Start), int(token.End)
		if start < position || end > len(statement) || end < start {
			return "", nil, ErrInvalid
		}
		text := statement[start:end]
		if token.Token == pgquery.Token_PARAM && len(values) > 0 {
			index, err := strconv.Atoi(strings.TrimPrefix(text, "$"))
			if err != nil || index < 1 || index > len(values) || len(parameters) >= 64 {
				return "", nil, ErrInvalid
			}
			parameter, cast, err := jdbcPostgresParameter(values[index-1].Value)
			if err != nil {
				return "", nil, err
			}
			output.WriteString(statement[position:start])
			output.WriteString("?" + cast)
			parameters = append(parameters, parameter)
			position = end
		} else if token.Token == pgquery.Token_Op && strings.Contains(text, "?") {
			output.WriteString(statement[position:start])
			output.WriteString(strings.ReplaceAll(text, "?", "??"))
			position = end
		}
	}
	output.WriteString(statement[position:])
	if len(values) > 0 && len(parameters) == 0 {
		return "", nil, ErrInvalid
	}
	return output.String(), parameters, nil
}

func jdbcPostgresParameter(value any) (jdbcworker.Parameter, string, error) {
	parameter := jdbcworker.Parameter{Kind: jdbcworker.Text}
	cast := ""
	var text string
	switch value := value.(type) {
	case nil:
		parameter.Kind = jdbcworker.Null
	case string:
		text = value
	case []byte:
		parameter.Kind, parameter.Data = jdbcworker.Binary, value
	case int:
		parameter.Kind, parameter.Integer = jdbcworker.Integer, int64(value)
	case int64:
		parameter.Kind, parameter.Integer = jdbcworker.Integer, value
	case int32:
		parameter.Kind, parameter.Integer = jdbcworker.Integer, int64(value)
	case uint32:
		parameter.Kind, parameter.Integer = jdbcworker.Integer, int64(value)
	case bool:
		text, cast = strconv.FormatBool(value), "::pg_catalog.bool"
	case float64:
		text, cast = strconv.FormatFloat(value, 'g', -1, 64), "::pg_catalog.float8"
	case time.Time:
		text, cast = value.Format(time.RFC3339Nano), "::pg_catalog.timestamptz"
	case []string, []int64, []int32, []uint32:
		var oid uint32
		switch value.(type) {
		case []string:
			oid, cast = pgtype.TextArrayOID, "::pg_catalog.text[]"
		case []int64:
			oid, cast = pgtype.Int8ArrayOID, "::pg_catalog.int8[]"
		case []int32:
			oid, cast = pgtype.Int4ArrayOID, "::pg_catalog.int4[]"
		case []uint32:
			oid, cast = pgtype.OIDArrayOID, "::pg_catalog.oid[]"
		}
		encoded, err := pgtype.NewMap().Encode(oid, pgtype.TextFormatCode, value, nil)
		if err != nil {
			return parameter, "", err
		}
		text = string(encoded)
	default:
		return parameter, "", fmt.Errorf("unsupported backend JDBC parameter: %T", value)
	}
	if parameter.Kind == jdbcworker.Text {
		parameter.Data = []byte(text)
	}
	return parameter, cast, nil
}

// AI/query tools have bounded ephemeral results, rather than browser cursor
// ownership. They consume one prefix and close that exact result before ending
// their transaction; neither closing nor retrying a response executes SQL again.
func (c *jdbcPostgresConn) userResult(ctx context.Context, statement string, budget *resultBudget, bound bool) (result Result, err error) {
	returning, err := postgresReturning(statement)
	if err != nil {
		return result, err
	}
	// These PostgreSQL statement families are atomic and can retain a cursor
	// inside their own RW transaction without imposing READ ONLY on Full access.
	// Session settings and commands such as VACUUM keep their native boundaries.
	roots, _ := aiSQLRoots(statement)
	owned := false
	defer func() {
		result.Returning = returning
		if returning {
			// A displayed RETURNING prefix is not an affected-row total.
			result.Affected, result.UpdateCountReported = 0, false
		}
		if !owned {
			if err != nil {
				returningTransactionResult(&result, result.TransactionState, true)
			}
			return
		}
		if err == nil {
			err = c.end(true)
			result.TransactionState = "unknown"
			if err == nil {
				result.TransactionState = "committed"
			}
		} else if c.end(false) == nil {
			result.TransactionState = "rolled_back"
		} else {
			result.TransactionState = "unknown"
			err = ErrRemote
		}
		if err != nil {
			returningTransactionResult(&result, result.TransactionState, true)
		}
	}()
	if c.state == 'I' && len(roots) == 1 {
		for _, kind := range []string{"SelectStmt", "VariableShowStmt", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt", "ExplainStmt", "ExecuteStmt", "FetchStmt"} {
			if roots[0][kind] != nil {
				if _, err := c.BeginTx(ctx, driver.TxOptions{}); err != nil {
					return result, err
				}
				owned = true
				break
			}
		}
	}
	limits := jdbcworker.Limits{Rows: min(100, budget.rows), CellBytes: MaxCellBytes, ResultBytes: max(1024, budget.bytes)}
	var native jdbcworker.Result
	if bound {
		query, _, bindErr := jdbcPostgresParameters(statement, nil, true)
		if bindErr != nil {
			return Result{}, bindErr
		}
		native, err = c.session.ExecuteAnalyzedPaged(ctx, query, limits)
	} else {
		native, err = c.session.ExecutePaged(ctx, statement, nil, limits)
	}
	c.observe(native)
	var collectErr error
	result, collectErr = postgresJDBCResult(native, statement, budget)
	if err == nil {
		err = collectErr
	}
	if err == nil && len(native.Columns) > 0 {
		state := addJDBCColumnComments(ctx, c.session, native.Columns, &result, budget)
		c.observe(jdbcworker.Result{TransactionState: state})
		if c.state != 'T' && c.state != 'I' {
			result.TransactionState = "unknown"
			if c.state == 'E' {
				result.TransactionState = "failed"
			}
			return result, ErrRemote
		}
	}
	if native.Cursor != 0 {
		result.Truncated = true
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		closeErr := c.session.CloseCursor(cleanup, native.Cursor)
		stop()
		if err == nil {
			err = closeErr
		}
	}
	if c.state == 'I' && err == nil {
		result.TransactionState = "committed"
	}
	return result, postgresJDBCError(err)
}

// The transaction owner supplies its end state; result-close errors can only
// hide rows. This never ends a caller's existing manual transaction.
func returningTransactionResult(result *Result, state string, hide bool) {
	returning := result.Returning
	for i := range result.ResultSets {
		part := &result.ResultSets[i]
		if part.Returning {
			returning = true
			part.TransactionState = state
			if hide {
				part.Rows = nil
			}
		}
	}
	if returning {
		result.TransactionState = state
		if hide {
			result.Rows = nil
		}
	}
}
