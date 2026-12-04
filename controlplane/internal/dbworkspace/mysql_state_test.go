package dbworkspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func mysqlStateTestDB(t *testing.T, engine string) *sql.DB {
	t.Helper()
	variable, port := "OPSCAIRN_MYSQL_TEST_PRIVATE", 13308
	if engine == "mariadb" {
		variable, port = "OPSCAIRN_MARIADB_TEST_PRIVATE", 13307
	}
	if engine == "mysql57" {
		variable, port, engine = "OPSCAIRN_MYSQL57_TEST_PRIVATE", 13309, "mysql"
	}
	file := os.Getenv(variable)
	if file == "" {
		t.Skip("designated CT161 native state target not selected")
	}
	payload, err := os.ReadFile(file)
	if err != nil {
		t.Fatal("native state credential unavailable")
	}
	defer clear(payload)
	var secret struct {
		Username string
		Password string
		Database string
	}
	if json.Unmarshal(payload, &secret) != nil || secret.Username != "opscairn_test" || secret.Database != "opscairn_acceptance" {
		t.Fatal("not the designated native state test account")
	}
	db, err := (&Service{}).openMySQL(context.Background(), Connection{Engine: engine, Address: "127.0.0.1", Port: port, Database: secret.Database, Username: secret.Username, TLSMode: "require"}, secret.Password)
	if err != nil {
		t.Fatal("native state connector unavailable")
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMySQLRealDeadlockKeepsUnknownNativeState(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb", "mysql57"} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			a, err := mysqlStateTestDB(t, engine).Conn(ctx)
			if err != nil {
				t.Fatal("first deadlock connection unavailable")
			}
			defer a.Close()
			b, err := mysqlStateTestDB(t, engine).Conn(ctx)
			if err != nil {
				t.Fatal("second deadlock connection unavailable")
			}
			defer b.Close()
			exec := func(conn *sql.Conn, sql string) {
				t.Helper()
				if _, err := conn.ExecContext(ctx, sql); err != nil {
					t.Fatal("deadlock setup failed")
				}
			}
			name := "native_deadlock_" + strconv.FormatInt(time.Now().UnixNano(), 10)
			exec(a, "CREATE TABLE "+name+" (id INT PRIMARY KEY, value INT) ENGINE=InnoDB")
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
				defer stop()
				a.ExecContext(cleanup, "ROLLBACK")
				b.ExecContext(cleanup, "ROLLBACK")
				if _, err := a.ExecContext(cleanup, "DROP TABLE "+name); err != nil {
					t.Error("deadlock test table was not cleaned up")
				}
			}()
			exec(a, "INSERT INTO "+name+" VALUES(1,0),(2,0)")
			exec(a, "START TRANSACTION")
			exec(b, "START TRANSACTION")
			exec(a, "UPDATE "+name+" SET value=1 WHERE id=1")
			exec(b, "UPDATE "+name+" SET value=1 WHERE id=2")
			first := make(chan error, 1)
			go func() {
				_, err := a.ExecContext(ctx, "UPDATE "+name+" SET value=2 WHERE id=2")
				first <- err
			}()
			_, secondErr := b.ExecContext(ctx, "UPDATE "+name+" SET value=2 WHERE id=1")
			firstErr := <-first
			victims := 0
			for index, outcome := range []error{firstErr, secondErr} {
				var native *mysql.MySQLError
				deadlock := errors.As(outcome, &native) && native.Number == 1213
				if outcome != nil && !deadlock {
					t.Fatal("did not reach native deadlock path")
				}
				if deadlock {
					victims++
				}
				conn := a
				if index == 1 {
					conn = b
				}
				state, err := mysqlSessionSettings(ctx, conn)
				if err != nil || !state.Automatic {
					t.Fatal("session observation changed or invented native deadlock state", state)
				}
			}
			if victims != 1 {
				t.Fatal("expected exactly one native deadlock victim")
			}
			exec(a, "ROLLBACK")
			exec(b, "ROLLBACK")
			var total int
			if err := a.QueryRowContext(ctx, "SELECT SUM(value) FROM "+name).Scan(&total); err != nil || total != 0 {
				t.Fatal("session-setting observations committed the survivor's writes")
			}
		})
	}
}

func TestMySQLRealSessionSettingsAndNativeBoundaries(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb", "mysql57"} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), QueryTimeout)
			defer cancel()
			db := mysqlStateTestDB(t, engine)
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal("native state connection unavailable")
			}
			defer conn.Close()
			check := func(automatic bool) {
				t.Helper()
				state, err := mysqlSessionSettings(ctx, conn)
				if err != nil || state.Automatic != automatic {
					t.Fatal("observed session settings mismatch", state)
				}
			}
			exec := func(sql string) {
				t.Helper()
				if _, err := conn.ExecContext(ctx, sql); err != nil {
					t.Fatal("native state statement failed")
				}
			}
			name := "native_state_" + strconv.FormatInt(time.Now().UnixNano(), 10)
			exec("CREATE TABLE " + name + " (id INT PRIMARY KEY, value VARCHAR(100)) ENGINE=InnoDB")
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
				defer stop()
				conn.ExecContext(cleanup, "ROLLBACK")
				if _, err := conn.ExecContext(cleanup, "DROP TABLE IF EXISTS "+name+", "+name+"_ddl"); err != nil {
					t.Error("native state tables were not cleaned up")
				}
			}()
			exec("INSERT INTO " + name + " VALUES (1,'initial')")
			check(true)
			readOutside := func(want string) {
				t.Helper()
				outside := mysqlStateTestDB(t, engine)
				var value string
				if err := outside.QueryRowContext(ctx, "SELECT value FROM "+name+" WHERE id=1").Scan(&value); err != nil || value != want {
					t.Fatal("setting observation or transaction boundary changed persistence", value)
				}
				outside.Close()
			}
			exec("START TRANSACTION")
			exec("UPDATE " + name + " SET value='pending' WHERE id=1")
			check(true)
			readOutside("initial")
			// Native repeated BEGIN commits the previous transaction, while
			// leaving the public session settings unchanged.
			exec("START TRANSACTION")
			check(true)
			readOutside("pending")
			exec("UPDATE " + name + " SET value='ddl_committed' WHERE id=1")
			exec("CREATE TABLE " + name + "_ddl (id INT)")
			check(true)
			readOutside("ddl_committed")
			exec("SET autocommit=0")
			check(false)
			exec("UPDATE " + name + " SET value='must_rollback' WHERE id=1")
			check(false)
			readOutside("ddl_committed")
			if _, err := conn.ExecContext(ctx, "UPDATE "+name+" SET missing_column=1"); err == nil {
				t.Fatal("native state error path did not fail")
			}
			check(false)
			exec("ROLLBACK")
			check(false)
			readOutside("ddl_committed")
			exec("SET autocommit=1")
			check(true)
		})
	}
}
