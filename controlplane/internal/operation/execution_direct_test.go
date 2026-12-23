package operation

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestDirectContract(t *testing.T) {
	for _, tc := range []struct{ action, raw string }{
		{"open_execution_session", "{}"},
		{"personal_copy_file", "{}"},
		{"request_private_input", "{}"},
		{"execute_shell", `{"session_id":"1","command":"pwd","reason":""}`},
		{"execute_shell", `{"session_id":"1","command":"pwd","private_output":false}`},
		{"execute_shell", `{"session_id":"1","command":"pwd","private_input_ref":"2"}`},
		{"execute_shell", `{"session_id":"1","command":"pwd","credential_ref":"3"}`},
		{"execute_shell", `{"session_id":"1","command":"pwd","command":"id"}`},
		{"execute_sql", `{"session_id":"1","sql":"SELECT 1","description":""}`},
		{"execute_sql", `{"session_id":"1","SQL":"SELECT 1"}`},
		{"execute_sql", `{"session_id":"1","sql":"SELECT 1","private_output":null}`},
		{"execute_sql", `{"session_id":"1","sql":"SELECT 1","database_id":"2"}`},
		{"query_sql", `{"database_id":"1","sql":"SELECT 1","session_id":"3"}`},
		{"list_background_executions", `null`},
		{"get_execution_output", `{"execution_id":"0"}`},
		{"edit_file", `{"session_id":"1","path":"/tmp/a","content":"new"}`},
		{"edit_file", `{"session_id":"1","old_string":"test","new_string":"\uD800"}`},
		{"read_file", `{"host_id":"7","path":"/tmp/a","cwd":"/","transport":"ssh"}`},
		{"get_execution_status", `{"session_id":"1","host_id":"2"}`},
		{"commit_transaction", "{}"},
	} {
		r, err := decodeDirect(tc.action, json.RawMessage(tc.raw))
		if err == nil {
			_, _, err = firstSessionTarget(InlineSessionToolVersion, tc.action, json.RawMessage(tc.raw), r)
		}
		if err == nil {
			t.Errorf("unexpectedly admitted %s %s", tc.action, tc.raw)
		}
	}
}

type directFixture struct {
	db       *sql.DB
	admin    *auth.User
	s        *ExecutionService
	read     *Service
	call     DirectCall
	database idgen.ID
	table    string
	revoked  atomic.Bool
}

func newDirectFixture(t *testing.T) *directFixture {
	t.Helper()
	ctx := t.Context()
	db := backgroundDatabase(t)
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(968)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "direct-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	actor, _, err := audit.CreateUser(ctx, "direct-operator")
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(db, audit, ids)
	databases := dbworkspace.New(db, ids, vault, access, audit)
	t.Cleanup(databases.CloseTransactions)
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	database, err := databases.Save(ctx, admin, 0, dbworkspace.Input{
		Name: "direct fixture", Engine: "postgres", Address: cfg.Host, Port: int(cfg.Port), Database: cfg.Database,
		Username: cfg.User, Password: &cfg.Password, TLSMode: "disable",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,true)`, actor.ID, database); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO hosts(id,name) VALUES(7,'test host');
INSERT INTO agents(id,host_id,credential_hash) VALUES('fixture-agent',7,'unavailable');
CREATE TABLE direct_probe(value integer); INSERT INTO direct_probe VALUES(0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES(7,$1,true)`, actor.ID); err != nil {
		t.Fatal(err)
	}
	var current string
	if err := db.QueryRow("SELECT current_schema()").Scan(&current); err != nil {
		t.Fatal(err)
	}
	s := NewExecutionService(db, ids, vault, access, audit, nil, nil, databases)
	t.Cleanup(s.Close)
	f := &directFixture{db: db, admin: admin, s: s, read: NewReadService(access, audit, databases), database: database, table: current + ".direct_probe"}
	f.call = DirectCall{Actor: actor, GrantID: ids.NewID(), WorkID: ids.NewID(), Check: func(ctx context.Context, scope string, target ResourceRef) error {
		if f.revoked.Load() {
			return authz.ErrDenied
		}
		switch scope {
		case "shell", "files.read", "files.write":
			if target == (ResourceRef{Kind: "host", ID: 7}) || scope == "shell" && target == (ResourceRef{}) {
				return ctx.Err()
			}
		case "database.read", "database.write":
			if target == (ResourceRef{Kind: "database", ID: database}) {
				return ctx.Err()
			}
		}
		return authz.ErrDenied
	}}
	return f
}

func (f *directFixture) next() DirectCall {
	call := f.call
	call.CallID = f.s.ids.NewID()
	return call
}

func (f *directFixture) execute(t *testing.T, action string, r ExecutionRequest) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.s.ExecuteDirect(t.Context(), f.next(), action, raw)
	if err != nil || out.Stop || out.Failed || !json.Valid(out.Data) {
		t.Fatalf("%s: %s %v", action, out.Data, err)
	}
	return out.Data
}

func (f *directFixture) refused(t *testing.T, call DirectCall, action string, r ExecutionRequest) {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.s.ExecuteDirect(t.Context(), call, action, raw)
	if err == nil || out.Data != nil {
		t.Fatalf("expected %s to reject, got %s %v", action, out.Data, err)
	}
}

func directSession(t *testing.T, raw json.RawMessage) idgen.ID {
	t.Helper()
	var view struct {
		Session ExecutionSessionView `json:"session"`
	}
	if json.Unmarshal(raw, &view) != nil || view.Session.ID <= 0 {
		t.Fatalf("missing session in %s", raw)
	}
	return view.Session.ID
}

func TestDirectDatabaseAndIsolation(t *testing.T) {
	f := newDirectFixture(t)
	ctx := t.Context()
	check := func(ctx context.Context) error {
		return f.call.Check(ctx, "database.read", ResourceRef{Kind: "database", ID: f.database})
	}
	if _, err := f.read.DatabaseMetadataDirect(ctx, f.call.Actor, check, f.database, "schemas", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.read.DatabaseMetadataDirect(ctx, f.call.Actor, nil, f.database, "schemas", "", ""); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("nil grant", err)
	}
	session := directSession(t, f.execute(t, "begin_transaction", ExecutionRequest{DatabaseID: f.database}))
	r := ExecutionRequest{SessionID: session}
	write := ExecutionRequest{SessionID: session, SQL: "UPDATE " + f.table + " SET value=value+1"}
	f.execute(t, "execute_sql", write)
	data := f.execute(t, "get_database_session_context", r)
	if !strings.Contains(string(data), `"transaction_state":"in_transaction"`) {
		t.Fatalf("missing transaction: %s", data)
	}
	query := ExecutionRequest{DatabaseID: f.database, SQL: "SELECT value FROM " + f.table}
	independent := f.execute(t, "query_sql", query)
	if !strings.Contains(string(independent), `"rows":[["0"]]`) || !strings.Contains(string(independent), `"isolated":true`) {
		t.Fatalf("query leaked transaction data %s", independent)
	}
	owned := f.execute(t, "execute_sql", ExecutionRequest{SessionID: session, SQL: query.SQL})
	if !strings.Contains(string(owned), `"rows":[["1"]]`) {
		t.Fatalf("lost pinned transaction %s", owned)
	}
	for _, mutate := range []func(*DirectCall){
		func(c *DirectCall) { c.WorkID++ }, func(c *DirectCall) { c.GrantID++ }, func(c *DirectCall) { c.Actor = &auth.User{ID: f.call.Actor.ID + 1} },
		func(c *DirectCall) {
			c.Check = func(context.Context, string, ResourceRef) error { return authz.ErrDenied }
		},
	} {
		call := f.next()
		mutate(&call)
		for _, action := range []string{"get_execution_status", "commit_transaction", "close_execution_session", "get_database_session_context"} {
			f.refused(t, call, action, r)
		}
	}
	f.refused(t, f.next(), "execute_shell", ExecutionRequest{SessionID: session, Command: "pwd"})
	f.refused(t, f.next(), "execute_sql", ExecutionRequest{SessionID: session, SQL: "COMMIT"})
	f.refused(t, f.next(), "query_sql", ExecutionRequest{DatabaseID: f.database, SQL: write.SQL})
	f.execute(t, "rollback_transaction", r)
	f.execute(t, "begin_transaction", r)
	call := f.next()
	raw, _ := json.Marshal(write)
	out, err := f.s.ExecuteDirect(ctx, call, "execute_sql", raw)
	if err != nil || out.Failed {
		t.Fatal(string(out.Data), err)
	}
	f.refused(t, call, "execute_sql", write)
	f.execute(t, "commit_transaction", r)
	f.execute(t, "get_execution_status", r)
	f.execute(t, "close_execution_session", r)
	f.refused(t, f.next(), "execute_sql", write)
	var value int
	if err := f.db.QueryRow("SELECT value FROM direct_probe").Scan(&value); err != nil || value != 1 {
		t.Fatalf("setup recorded duplicate or lost write: %d %v", value, err)
	}
	var valid bool
	if err := f.db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM sessions)
 AND NOT EXISTS(SELECT 1 FROM ai_models)
 AND NOT EXISTS(SELECT 1 FROM ai_conversations)
 AND NOT EXISTS(SELECT 1 FROM execution_reviews)
 AND NOT EXISTS(SELECT 1 FROM execution_sessions WHERE state<>'closed')
 AND NOT EXISTS(SELECT 1 FROM execution_operations WHERE mode IS NOT NULL OR policy_version IS NOT NULL
 OR conversation_id IS NOT NULL OR tool_id IS NOT NULL OR requires_approval OR direct_work_id IS DISTINCT FROM $1 OR status<>'completed')`, f.call.WorkID).Scan(&valid); err != nil || !valid {
		t.Fatal("direct operations unexpectedly relied on panel state", err)
	}
}

func TestDirectRevocationAndUnknown(t *testing.T) {
	f := newDirectFixture(t)
	ctx := t.Context()
	session := directSession(t, f.execute(t, "execute_sql", ExecutionRequest{DatabaseID: f.database, SQL: "SELECT 1"}))
	r := ExecutionRequest{SessionID: session}
	if _, err := f.db.Exec("UPDATE execution_operations SET status='unknown' WHERE action='execute_sql'"); err != nil {
		t.Fatal(err)
	}
	f.refused(t, f.next(), "execute_sql", ExecutionRequest{SessionID: session, SQL: "UPDATE " + f.table + " SET value=7"})
	f.execute(t, "get_database_session_context", r)
	if _, err := f.db.Exec("UPDATE database_grants SET execute_sql=false"); err != nil {
		t.Fatal(err)
	}
	f.refused(t, f.next(), "get_execution_status", r)
	f.refused(t, f.next(), "close_execution_session", r)
	f.revoked.Store(true)
	f.s.reviewIdleSession(session, time.Now())
	var state string
	if err := f.db.QueryRow("SELECT state FROM execution_sessions WHERE id=$1", session).Scan(&state); err != nil || state != "closed" {
		t.Fatal("revocation retained an idle handle", state, err)
	}
	if _, err := f.read.DatabaseMetadataDirect(ctx, f.call.Actor, func(ctx context.Context) error { return authz.ErrDenied }, f.database, "schemas", "", ""); !errors.Is(err, authz.ErrDenied) {
		t.Fatal(err)
	}
}

func TestDirectDeliveryRechecked(t *testing.T) {
	f := newDirectFixture(t)
	call := f.next()
	call.Check = func(ctx context.Context, scope string, target ResourceRef) error {
		var completed bool
		err := f.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM execution_operations WHERE id=$1 AND status='completed')", call.CallID).Scan(&completed)
		if err != nil || completed {
			return authz.ErrDenied
		}
		return f.call.Check(ctx, scope, target)
	}
	f.refused(t, call, "execute_sql", ExecutionRequest{DatabaseID: f.database, SQL: fmt.Sprintf("UPDATE %s SET value=4", f.table)})
	var value int
	if err := f.db.QueryRow("SELECT value FROM direct_probe").Scan(&value); err != nil || value != 4 {
		t.Fatal("result denial cannot undo a completed change", value, err)
	}
}
