package dbworkspace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
)

// A blocked driver close makes the old asynchronous sql.Tx cancellation race
// observable without scheduler sleeps. Cleanup must finish before its caller.
type cleanupConnector struct{ conn *cleanupConnection }

func (c cleanupConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c cleanupConnector) Driver() driver.Driver                        { return cleanupDriver{} }

type cleanupDriver struct{}

func (cleanupDriver) Open(string) (driver.Conn, error) { return nil, errors.New("use connector") }

type cleanupConnection struct {
	closing chan struct{}
	release chan struct{}
	closed  chan struct{}
}

func (*cleanupConnection) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*cleanupConnection) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *cleanupConnection) Close() error {
	close(c.closing)
	<-c.release
	close(c.closed)
	return nil
}
func (*cleanupConnection) ExecContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if ctx.Err() != nil || query != "ROLLBACK" {
		return nil, errors.New("cleanup did not use an independent rollback context")
	}
	return nil, errors.New("rollback failed")
}

func TestReadOnlyCleanupWaitsForDiscard(t *testing.T) {
	driverConn := &cleanupConnection{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	db := sql.OpenDB(cleanupConnector{driverConn})
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := rollbackReadOnly(conn)
		_ = conn.Close()
		done <- err
	}()
	<-driverConn.closing
	select {
	case <-done:
		t.Error("cleanup returned before the rejected connection was closed")
	default:
	}
	close(driverConn.release)
	if err := <-done; err == nil {
		t.Fatal("failed rollback was hidden")
	}
	select {
	case <-driverConn.closed:
	default:
		t.Fatal("driver was not closed")
	}
	if db.Stats().InUse != 0 || db.Stats().OpenConnections != 0 {
		t.Fatal("failed rollback retained the connection")
	}
}
