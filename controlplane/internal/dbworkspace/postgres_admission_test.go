package dbworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func TestPostgresReturningAdmissionUsesSQLTokens(t *testing.T) {
	for _, statement := range []string{
		"UPDATE items SET value=1 RETURNING *",
		"INSERT INTO items(value) VALUES(1) rEtUrNiNg value",
		"DELETE FROM items RETURNING value",
		"WITH changed AS (UPDATE items SET value=1 RETURNING *) SELECT * FROM changed",
		"UPDATE items SET value=1; DELETE FROM items RETURNING *",
		"EXPLAIN ANALYZE UPDATE items SET value=1 RETURNING *",
		"PREPARE change AS UPDATE items SET value=1 RETURNING *",
	} {
		if err := postgresExecutionAdmission(statement); !errors.Is(err, ErrSQLReturningUnsupported) {
			t.Errorf("RETURNING was admitted: %q: %v", statement, err)
		}
		for _, admission := range []func(string) string{ExecutionSQLAdmission, FullAccessSQLAdmission} {
			if code := admission(statement); code != "sql_returning_unsupported" {
				t.Errorf("tool admission lost unsupported RETURNING: %q: %s", statement, code)
			}
		}
	}
	for _, statement := range []string{
		"SELECT 'RETURNING', $$RETURNING$$, $text$RETURNING$text$",
		`SELECT E'escaped\'RETURNING', U&'RETURNING'`,
		`SELECT "RETURNING" FROM "returning"`,
		"UPDATE items SET value='RETURNING' /* RETURNING */ -- RETURNING\n",
		"SELECT 1 /* outer /* RETURNING */ comment */",
		"SELECT returning_value FROM items",
	} {
		if err := postgresExecutionAdmission(statement); err != nil {
			t.Errorf("literal, identifier or comment was rejected: %q: %v", statement, err)
		}
	}
}

func TestPostgresReturningRejectsWholeBatchBeforeDispatch(t *testing.T) {
	result, count := Result{}, 0
	err := executeStatements(context.Background(), nil, nil, []string{
		"UPDATE items SET value=1", "DELETE FROM items RETURNING *",
	}, &result, &count)
	if !errors.Is(err, ErrSQLReturningUnsupported) || count != 0 {
		t.Fatal("batch dispatched an earlier statement before rejecting RETURNING", count, err)
	}
	// Malformed SQL must still fail before the JDBC adapter opens a transaction.
	conn := &jdbcPostgresConn{state: 'I'}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	if _, err := conn.userResult(context.Background(), "SELECT 'unterminated", &budget, false); !errors.Is(err, ErrInvalid) || conn.state != 'I' {
		t.Fatal("JDBC executed or changed transaction state before rejection", err)
	}
}

func TestPostgresReturningServiceAdmission(t *testing.T) {
	server := executionTestDatabase(t)
	config, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_DATABASE_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("returning_gate_%d", time.Now().UnixNano())
	if _, err := server.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Exec("DROP SCHEMA " + schema + " CASCADE") })
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	source, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(source)); err != nil {
		t.Fatal(err)
	}
	ids, _ := idgen.New(978)
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	ctx := context.Background()
	audit := auth.NewService(db, time.Hour, 4, ids)
	actor, password, err := audit.CreateUserWithRole(ctx, "returning-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(db, audit, ids)
	service := New(db, ids, vault, access, audit)
	t.Cleanup(service.CloseTransactions)
	target, err := service.Save(ctx, actor, 0, Input{
		Name: "returning gate", Engine: "postgres", Address: config.Host, Port: int(config.Port),
		Database: config.Database, Username: config.User, TLSMode: "disable", Password: &config.Password,
	})
	if err != nil {
		t.Fatal(err)
	}
	probe := schema + ".write_probe"
	if _, err := server.Exec("CREATE TABLE " + probe + " (value integer); INSERT INTO " + probe + " VALUES(0)"); err != nil {
		t.Fatal(err)
	}
	statement := "UPDATE " + probe + " SET value=value+1; DELETE FROM " + probe + " RETURNING *"
	for _, transport := range []string{"native", "jdbc"} {
		t.Run(transport, func(t *testing.T) {
			if transport == "jdbc" {
				root := os.Getenv("OPSCAIRN_PG_RETURNING_JDBC_DIR")
				if root == "" {
					t.Skip("requires installed isolated JDBC acceptance binaries")
				}
				store, err := jdbcworker.NewStore(filepath.Join(root, "data"))
				if err != nil {
					t.Fatal(err)
				}
				worker, err := jdbcworker.InstalledConfig("java", filepath.Join(root, "worker-next.jar"))
				if err != nil {
					t.Fatal(err)
				}
				runtime, err := jdbcworker.NewRuntime(store, worker)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { runtime.Close() })
				service.WithGateway(gateway.New(db, access, audit, nil, nil)).WithJDBCDrivers(store).WithJDBCRuntime(runtime)
				if _, err := db.Exec("UPDATE database_connections SET jdbc_driver_id='postgresql-42.7.14' WHERE id=$1", target); err != nil {
					t.Fatal(err)
				}
			}
			if transport == "native" {
				if _, err := service.PlanSQL(ctx, actor, target, "BEGIN; "+statement+"; COMMIT"); !errors.Is(err, ErrSQLReturningUnsupported) {
					t.Fatal("legacy script plan admitted RETURNING", err)
				}
				for _, transaction := range []idgen.ID{0, 123} {
					if _, err := service.PrepareInTransaction(ctx, actor, token, target, statement, false, transaction); !errors.Is(err, ErrSQLReturningUnsupported) {
						t.Fatal("legacy preparation admitted RETURNING", err)
					}
				}
			} else {
				if _, err := service.PlanSQL(ctx, actor, target, "BEGIN; "+statement+"; COMMIT"); err != nil {
					t.Fatal("JDBC Workspace script was not plannable", err)
				}
				prepared, err := service.Prepare(ctx, actor, token, target, statement, false)
				if err != nil || !prepared.RequiresConfirmation {
					t.Fatal("JDBC RETURNING did not require human confirmation", err)
				}
			}
			result, queryErr := service.QueryReadOnly(ctx, actor, token, target, 1, "WITH changed AS (DELETE FROM "+probe+" RETURNING *) SELECT * FROM changed")
			var diagnostic *pgconn.PgError
			if !errors.As(queryErr, &diagnostic) || diagnostic.Code != "25006" || result.ErrorCode != diagnostic.Code {
				t.Fatalf("independent query did not preserve the PostgreSQL read-only violation: result code %q, err %v", result.ErrorCode, queryErr)
			}
			// Model a still-prepared payload from before this temporary gate was
			// installed. Run must reject it before consumption or target dispatch.
			id := ids.NewID()
			payload, _ := json.Marshal(preparedSQL{SQL: statement})
			sum := sha256.Sum256(payload)
			digest := hex.EncodeToString(sum[:])
			sealed := vault.Seal("database-sql:"+fmt.Sprint(id), payload)
			if _, err := db.Exec(`INSERT INTO database_executions(id,connection_id,user_id,session_hash,connection_version,sql_ciphertext,sql_sha256) VALUES($1,$2,$3,$4,1,$5,$6)`, id, target, actor.ID, secrets.Hash(token), sealed, digest); err != nil {
				t.Fatal(err)
			}
			if transport == "native" {
				if err := service.Run(ctx, actor, token, id, digest); !errors.Is(err, ErrSQLReturningUnsupported) {
					t.Fatal("legacy prepared RETURNING was dispatched", err)
				}
			}
			session, err := service.OpenExecutionSession(ctx, actor, token, target)
			if err != nil {
				t.Fatal("open real execution session", err)
			}
			defer session.Close()
			revision, state := session.Snapshot()
			for _, full := range []bool{false, true} {
				if transport == "jdbc" {
					continue // Positive JDBC AI RETURNING has its own product test.
				}
				var next uint64
				var observed string
				if full {
					_, next, observed, err = session.ApplyFullAccessSQL(ctx, actor, token, statement, revision)
				} else {
					_, next, observed, err = session.Apply(ctx, actor, token, "execute", statement, revision)
				}
				if !errors.Is(err, ErrSQLReturningUnsupported) || next != revision || observed != state {
					t.Fatal("RETURNING changed the original AI session before rejection", full, next, observed, err)
				}
			}
			if _, _, _, err := session.ApplyFullAccessSQL(ctx, actor, token, "SELECT 'RETURNING' /* RETURNING */", revision); err != nil {
				t.Fatal("ordinary SELECT containing literal/comment stopped working", err)
			}
			transaction, err := service.BeginTransaction(ctx, actor, token, target)
			if err != nil {
				t.Fatal("open real manual transaction", err)
			}
			if transport == "native" {
				if _, err := service.PrepareInTransaction(ctx, actor, token, target, statement, false, transaction.ID); !errors.Is(err, ErrSQLReturningUnsupported) {
					t.Fatal("legacy manual session admitted RETURNING", err)
				}
			} else if prepared, err := service.PrepareInTransaction(ctx, actor, token, target, statement, false, transaction.ID); err != nil || !prepared.RequiresConfirmation {
				t.Fatal("JDBC manual RETURNING did not require confirmation", err)
			}
			if _, err := service.EndTransaction(ctx, actor, token, transaction.ID, false, transaction.Revision); err != nil {
				t.Fatal("rejected RETURNING invalidated manual transaction", err)
			}
			var value int
			if err := server.QueryRow("SELECT value FROM " + probe).Scan(&value); err != nil || value != 0 {
				t.Fatal("rejected batch changed its real database target", value, err)
			}
		})
	}
}
