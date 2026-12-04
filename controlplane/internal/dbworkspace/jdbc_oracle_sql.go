package dbworkspace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// Reuse the application-owned single-handle JDBC transport and bounded fact
// reader. Oracle keeps its own transaction SQL and user-result collector.
type jdbcOracleConn struct{ *jdbcMySQLConn }

func (c *jdbcOracleConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if options.Isolation != driver.IsolationLevel(sql.LevelDefault) {
		return nil, ErrInvalid
	}
	if err := c.begin(ctx); err != nil {
		return nil, err
	}
	if options.ReadOnly {
		if _, err := c.run(ctx, "SET TRANSACTION READ ONLY", nil); err != nil {
			return nil, err
		}
	}
	return &jdbcOracleTx{conn: c}, nil
}

func (c *jdbcOracleConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *jdbcOracleConn) Ping(ctx context.Context) error {
	_, err := c.run(ctx, "SELECT 1 FROM SYS.DUAL", nil)
	return err
}

func (c *jdbcOracleConn) finish(ctx context.Context, commit bool) error {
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

type jdbcOracleTx struct{ conn *jdbcOracleConn }

func (tx *jdbcOracleTx) Commit() error {
	ctx, cancel := context.WithTimeout(context.Background(), QueryTimeout)
	defer cancel()
	return tx.conn.finish(ctx, true)
}

func (tx *jdbcOracleTx) Rollback() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return tx.conn.finish(ctx, false)
}
