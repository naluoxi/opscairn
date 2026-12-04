package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// This opt-in experiment tests the server boundary before any table-based AI
// query is enabled: a fresh read-only connection can own explicit read locks
// without committing or borrowing an existing execution transaction.
func TestMySQLRealReadOnlyCatalogLock(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb", "mysql57"} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			a, err := mysqlStateTestDB(t, engine).Conn(ctx)
			if err != nil {
				t.Fatal("read-lock experiment connection unavailable")
			}
			defer a.Close()
			b, err := mysqlStateTestDB(t, engine).Conn(ctx)
			if err != nil {
				t.Fatal("read-lock DDL connection unavailable")
			}
			defer b.Close()
			exec := func(conn *sql.Conn, statement string) {
				t.Helper()
				if _, err := conn.ExecContext(ctx, statement); err != nil {
					t.Fatal("read-lock experiment setup failed", err)
				}
			}
			name := "native_catalog_lock_" + strconv.FormatInt(time.Now().UnixNano(), 10)
			exec(a, "CREATE TABLE "+name+" (id INT PRIMARY KEY, value INT) ENGINE=InnoDB")
			exec(a, "INSERT INTO "+name+" VALUES(1,10)")
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
				defer stop()
				a.ExecContext(cleanup, "ROLLBACK")
				a.ExecContext(cleanup, "UNLOCK TABLES")
				if _, err := b.ExecContext(cleanup, "DROP TABLE "+name); err != nil {
					t.Error("read-lock experiment table cleanup failed")
				}
			}()
			exec(a, "SET SESSION TRANSACTION READ ONLY")
			exec(a, "SET autocommit=0")
			exec(a, "LOCK TABLES "+name+" READ")
			var kind, storage string
			if err := a.QueryRowContext(ctx, "SELECT TABLE_TYPE,ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=?", name).Scan(&kind, &storage); err != nil || kind != "BASE TABLE" || storage != "InnoDB" {
				t.Fatal("catalog could not be inspected while holding native read lock", err)
			}
			var value int
			if err := a.QueryRowContext(ctx, "SELECT value FROM "+name+" WHERE id=1").Scan(&value); err != nil || value != 10 {
				t.Fatal("locked read failed", err)
			}
			state, err := mysqlSessionSettings(ctx, a)
			if err != nil || !state.DefaultReadOnly || state.Automatic {
				t.Fatal("server did not retain its acknowledged read-only default", state, err)
			}
			exec(b, "SET SESSION lock_wait_timeout=1")
			_, ddlErr := b.ExecContext(ctx, "ALTER TABLE "+name+" ADD COLUMN changed INT")
			var native *mysql.MySQLError
			if !errors.As(ddlErr, &native) || native.Number != 1205 {
				t.Fatal("concurrent DDL escaped the pinned object lock")
			}
			if err := a.QueryRowContext(ctx, "SELECT value FROM "+name+" WHERE id=1").Scan(&value); err != nil || value != 10 {
				t.Fatal("DDL contention invalidated the locked read")
			}
			t.Log("fresh read-only connection retained catalog access, acknowledged read-only defaults and DDL exclusion")
		})
	}
}
