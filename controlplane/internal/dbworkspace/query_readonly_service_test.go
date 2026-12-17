package dbworkspace

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func newQueryTestService(t *testing.T) (*Service, *auth.User, string, idgen.ID) {
	t.Helper()
	adminDB := executionTestDatabase(t)
	config, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_DATABASE_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	schema := "query_service_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := adminDB.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := adminDB.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config.RuntimeParams["search_path"] = schema
	controlDB := stdlib.OpenDB(*config)
	t.Cleanup(func() { controlDB.Close() })
	source, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controlDB.Exec(string(source)); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(974)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	audit := auth.NewService(controlDB, time.Hour, 4, ids)
	admin, password, err := audit.CreateUserWithRole(ctx, "query-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	service := New(controlDB, ids, vault, authz.NewService(controlDB, audit, ids), audit)
	t.Cleanup(service.CloseTransactions)
	target, err := service.Save(ctx, admin, 0, Input{
		Name: "isolated query target", Engine: "postgres", Address: config.Host, Port: int(config.Port),
		Database: config.Database, Username: config.User, TLSMode: "disable", Password: &config.Password,
	})
	if err != nil {
		t.Fatal(err)
	}
	return service, admin, token, target
}

func TestQueryReadOnlyServiceBindsAuthorizationAndTargetVersion(t *testing.T) {
	service, admin, _, target := newQueryTestService(t)
	ctx := t.Context()
	controlDB, audit := service.db, service.audit
	actor, password, err := audit.CreateUser(ctx, "query-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controlDB.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,false)", actor.ID, target); err != nil {
		t.Fatal(err)
	}
	connection, err := service.connection(ctx, actor, target, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		token   string
		version idgen.Long
		want    error
	}{
		{token, 0, ErrInvalid},
		{token, connection.Version + 1, ErrConflict},
		{"", connection.Version, authz.ErrDenied},
	} {
		if _, err := service.QueryReadOnly(ctx, actor, item.token, target, item.version, "SELECT 1"); !errors.Is(err, item.want) {
			t.Fatalf("invalid query admission: version=%d want=%v got=%v", item.version, item.want, err)
		}
	}
	result, err := service.QueryReadOnly(ctx, actor, token, target, connection.Version, "SELECT pg_backend_pid(), current_setting('transaction_read_only')")
	if err != nil || len(result.Rows) != 1 || *result.Rows[0][1] != "on" {
		t.Fatalf("authorized query did not use native read-only transaction: result=%+v err=%v", result, err)
	}
	pid := *result.Rows[0][0]
	result, err = service.QueryReadOnly(ctx, actor, token, target, connection.Version, "SELECT pg_backend_pid()")
	if err != nil || len(result.Rows) != 1 || *result.Rows[0][0] == pid {
		t.Fatalf("query reused its earlier physical session: result=%+v err=%v", result, err)
	}
	for _, sql := range []string{"SELECT 1; BEGIN", "SELECT 1; UPDATE sample SET value=2"} {
		if _, err := service.Prepare(ctx, actor, token, target, sql, false); !errors.Is(err, ErrReadOnlySQL) {
			t.Fatalf("unsupported batch was prepared: %v", err)
		}
	}
	var admitted int
	if err := controlDB.QueryRow("SELECT count(*) FROM database_executions WHERE connection_id=$1", target).Scan(&admitted); err != nil || admitted != 0 {
		t.Fatalf("unsupported batch reached the execution ledger: count=%d err=%v", admitted, err)
	}
	batch := "SELECT pg_backend_pid(), current_setting('transaction_read_only'); SELECT pg_backend_pid(); SELECT 1/0; SELECT 4"
	prepared, err := service.Prepare(ctx, actor, token, target, batch, false)
	if err != nil || prepared.RequiresConfirmation {
		t.Fatalf("read-only batch preparation: %+v, %v", prepared, err)
	}
	if err := service.Run(ctx, actor, token, prepared.ID, prepared.Digest); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var completed Execution
	for time.Now().Before(deadline) {
		completed, err = service.Status(ctx, actor, token, prepared.ID)
		if err != nil {
			t.Fatal(err)
		}
		if completed.Status != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if completed.Status != "failed" || completed.Result == nil || len(completed.Result.ResultSets) != 3 {
		t.Fatalf("batch did not stop on the third statement and retain its prefix: %+v", completed)
	}
	first, second, failed := completed.Result.ResultSets[0], completed.Result.ResultSets[1], completed.Result.ResultSets[2]
	if len(first.Rows) != 1 || len(second.Rows) != 1 || *first.Rows[0][1] != "on" || *first.Rows[0][0] == *second.Rows[0][0] ||
		first.TransactionState != "rolled_back" || second.TransactionState != "rolled_back" || failed.ErrorCode != "22012" {
		t.Fatalf("batch lost independent transactions or diagnostic: %+v", completed.Result)
	}
	if _, err := service.OpenExecutionSession(ctx, actor, token, target); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("read-only grant opened an AI execution session: %v", err)
	}
	if _, err := controlDB.Exec("UPDATE database_grants SET execute_sql=true WHERE user_id=$1 AND connection_id=$2", actor.ID, target); err != nil {
		t.Fatal(err)
	}
	execute, err := service.OpenExecutionSession(ctx, actor, token, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(execute.Close)
	contextView, err := service.GetExecutionSessionContext(ctx, actor, token, execute.ID)
	if err != nil || contextView.State != "active" || contextView.TransactionState != "idle" || contextView.ReadOnly == nil || *contextView.ReadOnly {
		t.Fatalf("authorized session context was not observed: result=%+v err=%v", contextView, err)
	}
	if _, err := service.GetExecutionSessionContext(ctx, admin, token, execute.ID); !errors.Is(err, authz.ErrNotFound) {
		t.Fatal("session context crossed the original owner", err)
	}
	if _, err := service.GetExecutionSessionContext(ctx, actor, "different-login", execute.ID); !errors.Is(err, authz.ErrNotFound) {
		t.Fatal("session context crossed the original login", err)
	}
	if !execute.live.Load() {
		t.Fatal("unauthorized observation closed another owner's session")
	}
	if _, err := controlDB.Exec("UPDATE database_connections SET version=version+1 WHERE id=$1", target); err != nil {
		t.Fatal(err)
	}
	if _, err := service.QueryReadOnly(ctx, actor, token, target, connection.Version, "SELECT 1"); !errors.Is(err, ErrConflict) {
		t.Fatal("query silently accepted a changed target configuration", err)
	}
	if _, err := service.GetExecutionSessionContext(ctx, actor, token, execute.ID); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("session context ignored the pinned connection version", err)
	}
	if execute.live.Load() {
		t.Fatal("context check retained a stale target connection")
	}
	revoked, err := service.OpenExecutionSession(ctx, actor, token, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(revoked.Close)
	if _, err := controlDB.Exec("DELETE FROM database_grants WHERE user_id=$1 AND connection_id=$2", actor.ID, target); err != nil {
		t.Fatal(err)
	}
	if _, err := service.QueryReadOnly(ctx, actor, token, target, connection.Version+1, "SELECT 1"); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("query ignored resource revocation", err)
	}
	if _, err := service.GetExecutionSessionContext(ctx, actor, token, revoked.ID); !errors.Is(err, authz.ErrDenied) && !errors.Is(err, authz.ErrNotFound) {
		t.Fatal("session context ignored resource revocation", err)
	}
	if revoked.live.Load() {
		t.Fatal("context check retained a revoked target connection")
	}
}
