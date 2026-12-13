package dbworkspace

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestMySQLRealGuardedQueryObjects(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb", "mysql57"} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), QueryTimeout)
			defer cancel()
			db := mysqlStateTestDB(t, engine)
			name := "native_query_" + strconv.FormatInt(time.Now().UnixNano(), 10)
			for _, statement := range []string{
				"CREATE TABLE " + name + " (id INT PRIMARY KEY,value VARCHAR(30),password VARCHAR(30)) ENGINE=InnoDB",
				"INSERT INTO " + name + " VALUES(1,'visible','private')",
				"CREATE VIEW " + name + "_view AS SELECT id,value FROM " + name,
				"CREATE TABLE " + name + "_generated (id INT, derived INT GENERATED ALWAYS AS (id+1)) ENGINE=InnoDB",
			} {
				if _, err := db.ExecContext(ctx, statement); err != nil {
					t.Fatal("guarded query test setup failed")
				}
			}
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
				defer stop()
				if _, err := db.ExecContext(cleanup, "DROP VIEW "+name+"_view"); err != nil {
					t.Error("guarded query view cleanup failed")
				}
				if _, err := db.ExecContext(cleanup, "DROP TABLE "+name+", "+name+"_generated"); err != nil {
					t.Error("guarded query table cleanup failed")
				}
			}()
			metadata := "SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='" + name + "'"
			catalog, err := guardedMySQLQuery(ctx, db, "opscairn_acceptance", metadata, nil)
			if err != nil || catalog.TransactionState != "rollback_acknowledged" || len(catalog.Rows) != 1 || len(catalog.Rows[0]) != 1 || catalog.Rows[0][0] == nil || *catalog.Rows[0][0] != name {
				t.Fatal("independent metadata query lost read-only cleanup or exact results", err)
			}
			for _, statement := range []string{
				"SELECT value FROM " + name + " WHERE id=1",
				"SELECT q.value FROM " + name + " AS q WHERE q.id=1",
				"SELECT a.value FROM " + name + " a JOIN " + name + " b ON a.id=b.id WHERE b.id=1",
			} {
				result, err := guardedMySQLQuery(ctx, db, "opscairn_acceptance", statement, nil)
				if err != nil || result.TransactionState != "rollback_acknowledged" || len(result.Rows) != 1 || len(result.Rows[0]) != 1 || result.Rows[0][0] == nil || *result.Rows[0][0] != "visible" {
					t.Fatal("actual locked base table query failed", err)
				}
			}
			for _, statement := range []string{"SELECT * FROM " + name, "SELECT password FROM " + name} {
				result, err := guardedMySQLQuery(ctx, db, "opscairn_acceptance", statement, nil)
				if err != nil || len(result.Rows) != 1 {
					t.Fatal("credential-like column names rejected in the query", err)
				}
			}
			for _, tc := range []struct {
				statement string
				want      error
			}{
				{"SELECT * FROM " + name + "_view", ErrQueryCapability},
				{"SELECT * FROM " + name + "_generated", ErrQueryCapability},
				{"SELECT * FROM other_database." + name, ErrSQLResourceScope},
				{"SELECT * FROM write_view", ErrQueryCapability},
			} {
				result, err := guardedMySQLQuery(ctx, db, "opscairn_acceptance", tc.statement, nil)
				if !errors.Is(err, tc.want) || len(result.Rows) != 0 {
					t.Fatal("unchecked objects reached model result", err)
				}
			}
			checked := false
			result, err := guardedMySQLQuery(ctx, db, "opscairn_acceptance", "SELECT value FROM "+name+" WHERE id=1", func(ctx context.Context) error {
				other := mysqlStateTestDB(t, engine)
				defer other.Close()
				conn, err := other.Conn(ctx)
				if err != nil {
					return err
				}
				defer conn.Close()
				if _, err = conn.ExecContext(ctx, "SET SESSION lock_wait_timeout=1"); err != nil {
					return err
				}
				_, err = conn.ExecContext(ctx, "RENAME TABLE "+name+" TO "+name+"_replaced")
				var native *mysql.MySQLError
				if !errors.As(err, &native) || native.Number != 1205 {
					t.Fatal("object replacement escaped the exact query's catalog lock")
				}
				checked = true
				return nil
			})
			if err != nil || !checked || len(result.Rows) != 1 {
				t.Fatal("guarded query did not consume its locked actual object facts", err)
			}
			if _, err := db.ExecContext(ctx, "DELETE FROM "+name); err != nil {
				t.Fatal("empty table setup failed")
			}
			result, err = guardedMySQLQuery(ctx, db, "opscairn_acceptance", "SELECT id FROM "+name, nil)
			if err != nil || len(result.Rows) != 0 || len(result.Columns) != 1 {
				t.Fatal("empty base table did not retain server read-only default and rollback response", err)
			}
			t.Log("actual locked base tables, aliases, joins and empty tables passed; views, generated expressions, and cross-database targets denied")
		})
	}
}
