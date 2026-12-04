package dbworkspace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// MySQL's original catalog checks and independent query coordinator use this
// adapter on one authorized JDBC handle. It cannot reconnect a lost connection.
type jdbcMySQLConn struct {
	session *jdbcworker.Session
	manual  bool
	closed  bool
	state   string
}

func (c *jdbcMySQLConn) valid() bool {
	select {
	case <-c.session.Done():
		return false
	default:
		return !c.closed
	}
}

func (c *jdbcMySQLConn) Prepare(string) (driver.Stmt, error) { return nil, ErrQueryCapability }
func (c *jdbcMySQLConn) CheckNamedValue(value *driver.NamedValue) error {
	if converted, ok := value.Value.(driver.Valuer); ok {
		var err error
		value.Value, err = converted.Value()
		return err
	}
	return nil
}

func (c *jdbcMySQLConn) run(ctx context.Context, statement string, values []driver.NamedValue) (jdbcworker.Result, error) {
	if !c.valid() {
		return jdbcworker.Result{}, ErrRemote
	}
	var parameters []jdbcworker.Parameter
	for _, value := range values {
		parameter, cast, err := jdbcPostgresParameter(value.Value)
		if err != nil || cast != "" {
			return jdbcworker.Result{}, ErrInvalid
		}
		parameters = append(parameters, parameter)
	}
	result, err := c.session.Execute(ctx, statement, parameters, jdbcworker.Limits{})
	c.state = mysqlJDBCTransactionState(result.TransactionState)
	if err != nil || !result.Known {
		c.state = "unknown"
	}
	return result, err
}

func (c *jdbcMySQLConn) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.session.Close(ctx)
}

func (c *jdbcMySQLConn) begin(ctx context.Context) error {
	if !c.valid() || c.manual {
		return ErrConflict
	}
	_, err := c.session.Begin(ctx)
	if err == nil {
		c.manual = true
	}
	return err
}

func (c *jdbcMySQLConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *jdbcMySQLConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if options.Isolation != driver.IsolationLevel(sql.LevelDefault) {
		return nil, ErrInvalid
	}
	if err := c.begin(ctx); err != nil {
		return nil, err
	}
	if options.ReadOnly {
		if _, err := c.run(ctx, "START TRANSACTION READ ONLY", nil); err != nil {
			return nil, err
		}
	}
	return &jdbcMySQLTx{conn: c}, nil
}

type jdbcMySQLTx struct{ conn *jdbcMySQLConn }

func (tx *jdbcMySQLTx) Commit() error   { return tx.conn.end(true) }
func (tx *jdbcMySQLTx) Rollback() error { return tx.conn.end(false) }

func (c *jdbcMySQLConn) end(commit bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), QueryTimeout)
	defer cancel()
	var result jdbcworker.Result
	var err error
	if commit {
		result, err = c.session.Commit(ctx)
	} else {
		result, err = c.session.Rollback(ctx)
	}
	if err == nil && (!result.Known || result.Manual) {
		return ErrRemote
	}
	if err == nil {
		c.manual = false
	}
	return err
}

func (c *jdbcMySQLConn) ExecContext(ctx context.Context, statement string, values []driver.NamedValue) (driver.Result, error) {
	if len(values) == 0 {
		switch strings.ToUpper(strings.TrimSpace(statement)) {
		case "SET AUTOCOMMIT=0":
			return driver.RowsAffected(0), c.begin(ctx)
		case "COMMIT", "ROLLBACK":
			return driver.RowsAffected(0), c.end(strings.EqualFold(strings.TrimSpace(statement), "COMMIT"))
		}
	}
	result, err := c.run(ctx, statement, values)
	return driver.RowsAffected(result.Affected), err
}

func (c *jdbcMySQLConn) QueryContext(ctx context.Context, statement string, values []driver.NamedValue) (driver.Rows, error) {
	result, err := c.run(ctx, statement, values)
	if err != nil {
		return nil, err
	}
	// Only fixed backend facts use this path. User results use the existing
	// bounded collector directly so a truncated prefix stays explicitly marked.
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

func (c *jdbcMySQLConn) Ping(ctx context.Context) error {
	_, err := c.run(ctx, "SELECT 1", nil)
	return err
}
