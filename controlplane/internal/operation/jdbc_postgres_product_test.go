package operation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

// Explicitly selected real JDBC/SSH acceptance. Only the Reviewer response is
// controlled; authentication, policy/fingerprints, audit, gateway, JDBC and SQL
// are production implementations. This is not a vendor-model acceptance test.
func jdbcProductFixture(t *testing.T) *approvalReviewFixture {
	t.Helper()
	root := os.Getenv("OPSCAIRN_PG_JDBC_ACCEPTANCE_DIR")
	if root == "" {
		t.Skip("requires dedicated OPSCAIRN_PG_JDBC_ACCEPTANCE_DIR")
	}
	return jdbcProductFixtureAt(t, root, "/work/dev/jdbc-pg-product-", false)
}

func jdbcProductFixtureAt(t *testing.T, root, prefix string, workerInRoot bool) *approvalReviewFixture {
	t.Helper()
	root, err := filepath.Abs(root)
	if err != nil || !strings.Contains(root, prefix) {
		t.Fatal("requires an isolated cloud acceptance directory")
	}
	var private struct {
		Password      string   `json:"postgres_password"`
		MasterKey     string   `json:"master_key"`
		AdminPassword string   `json:"admin_password"`
		Database      idgen.ID `json:"connection_id"`
	}
	payload, err := os.ReadFile(filepath.Join(root, "private.json"))
	if err != nil || json.Unmarshal(payload, &private) != nil || private.Database <= 0 {
		t.Fatal("isolated acceptance configuration unavailable")
	}
	clear(payload)
	config, err := pgx.ParseConfig("host=127.0.0.1 port=15432 dbname=opscairn_jdbc_acceptance user=opscairn sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.Password = private.Password
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	ids, err := idgen.New(979)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(private.MasterKey)
	if err != nil {
		t.Fatal("fixture credential vault unavailable")
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	ctx := context.Background()
	admin, _, err := audit.Authenticate(ctx, "admin", private.AdminPassword)
	if err != nil {
		t.Fatal("fixture admin login failed")
	}
	actor, password, err := audit.CreateUser(ctx, "jdbc_ai_"+strconv.FormatInt(time.Now().UnixNano(), 10))
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(db, audit, ids)
	ssh := sshaccess.NewService(db, ids, vault, access, audit)
	paths := gateway.New(db, access, audit, nil, ssh.GatewayClient)
	ssh.WithGateway(paths)
	store, err := jdbcworker.NewStore(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	workerPath := filepath.Join(filepath.Dir(root), "jdbc-pg-20261116", "worker-next.jar")
	if workerInRoot {
		workerPath = filepath.Join(root, "worker.jar")
	}
	worker, err := jdbcworker.InstalledConfig(filepath.Join(root, "java-trusted"), workerPath)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jdbcworker.NewRuntime(store, worker)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runtime.Close() })
	databases := dbworkspace.New(db, ids, vault, access, audit).WithGateway(paths).WithJDBCDrivers(store).WithJDBCRuntime(runtime)
	t.Cleanup(databases.CloseTransactions)
	if _, err := db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,true)", actor.ID, private.Database); err != nil {
		t.Fatal(err)
	}
	settings := systemsettings.New(db, audit)
	chat := aichat.New(db, ids, vault, access, audit).WithApprovalReview(settings)
	t.Cleanup(chat.Close)
	key := "controlled-local-reviewer"
	model, err := chat.SaveModel(ctx, admin, 0, aichat.ModelInput{
		Name: "JDBC controlled reviewer", Protocol: "responses", BaseURL: "http://127.0.0.1:1/v1",
		Model: "controlled", SystemPrompt: aichat.DefaultPrompt, MaxOutputTokens: 4096,
		CacheMode: "default", Enabled: true, APIKey: &key,
	})
	if err != nil {
		t.Fatal(err)
	}
	value, _ := json.Marshal(fmt.Sprint(model))
	current, err := settings.List(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var version idgen.Long
	for _, setting := range current {
		if setting.Key == systemsettings.ApprovalReviewModelID {
			version = setting.Version
		}
	}
	if _, err := settings.Put(ctx, admin, systemsettings.ApprovalReviewModelID, value, version); err != nil {
		t.Fatal(err)
	}
	conversation, err := chat.Create(ctx, actor, model)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE ai_conversations SET tool_version=9 WHERE id=$1", conversation.ID); err != nil {
		t.Fatal(err)
	}
	reviewer := &controlledApprovalReviewer{Service: chat}
	execution := operation.NewExecutionService(db, ids, vault, access, audit, nil, nil, databases).WithReviewer(reviewer)
	t.Cleanup(execution.Close)
	f := &approvalReviewFixture{
		db: db, ids: ids, vault: vault, actor: actor, admin: admin, token: token,
		conversation: conversation.ID, turn: ids.NewID(), database: private.Database,
		databases: databases, execution: execution, settings: settings, reviewer: reviewer,
	}
	if _, err := db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES($1,$2,$3,'Inspect jdbc_pg_product and update only explicitly requested rows.','running')`, f.turn, f.conversation, actor.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPostgresJDBCProductReadBoundaries(t *testing.T) {
	f := jdbcProductFixture(t)
	ctx := context.Background()
	connections, err := f.databases.List(ctx, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	var version idgen.Long
	for _, connection := range connections {
		if connection.ID == f.database {
			version = connection.Version
		}
	}
	r, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "SHOW transaction_read_only")
	if err != nil || len(r.Rows) != 1 || *r.Rows[0][0] != "on" || r.TransactionState != "rolled_back" {
		t.Fatal("query did not confirm native READ ONLY and cleanup", err)
	}
	r, err = f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "SELECT id FROM public.jdbc_pg_product ORDER BY id")
	if err != nil || len(r.Rows) != 100 || !r.Truncated || r.CursorID != 0 || r.TransactionState != "rolled_back" {
		t.Fatal("independent query lost its bounded prefix or retained a browser cursor", err)
	}
	audit := auth.NewService(f.db, time.Hour, 4, f.ids)
	access := authz.NewService(f.db, audit, f.ids)
	registry := aitools.New(nil, access, f.databases, operation.NewReadService(access, audit, f.databases), time.Minute)
	arguments, _ := json.Marshal(map[string]string{"database_id": fmt.Sprint(f.database), "kind": "columns", "schema": "public", "table": "jdbc_pg_product"})
	outcome, err := registry.Execute(ctx, f.actor, aitools.Call{Name: "get_database_schema", Arguments: arguments, SessionToken: f.token})
	if err != nil || strings.Contains(string(outcome.Data), "column_default") || strings.Contains(string(outcome.Data), `"default"`) {
		t.Fatal("schema tool lost JDBC login binding or exposed defaults", err)
	}
	var metadata struct {
		Columns []string    `json:"columns"`
		Rows    [][]*string `json:"rows"`
	}
	if json.Unmarshal(outcome.Data, &metadata) != nil || len(metadata.Columns) != 3 || len(metadata.Rows) != 2 {
		t.Fatal("schema tool did not preserve its original field projection")
	}
	if _, err := registry.Execute(ctx, f.actor, aitools.Call{Name: "get_database_schema", Arguments: arguments}); err == nil {
		t.Fatal("JDBC schema tool accepted a missing original login")
	}
	t.Log("PASS independent query confirms native READ ONLY/rollback and100-row prefix; AI schema retains login, redaction and browse-only permission")
	session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	revision, _ := session.Snapshot()
	var before, after int
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='gateway.open'").Scan(&before); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	_, _, state, err := session.ApplyFullAccessSQL(limited, f.actor, f.token, "SELECT pg_catalog.pg_sleep(20)", revision)
	cancel()
	if err == nil || state != "lost" {
		t.Fatal("cancelled JDBC execution session remained reusable", state, err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='gateway.open'").Scan(&after); err != nil || after <= before {
		t.Fatal("real cancellation did not use the original authorized auxiliary route", err)
	}
	if _, _, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT 1", revision); err == nil {
		t.Fatal("lost original JDBC session was reused")
	}
	fresh, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	revision, _ = fresh.Snapshot()
	r, _, _, err = fresh.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT 77", revision)
	if err != nil || len(r.Rows) != 1 || *r.Rows[0][0] != "77" {
		t.Fatal("explicit new JDBC session failed after original timeout", err)
	}
	t.Log("PASS real execution-session timeout cancels through original SSH, loses the old handle without reconnect/replay and permits an explicit new Open")
	if err := access.SetDatabaseGrants(ctx, f.admin, f.database, []authz.DatabaseGrant{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "SELECT 1"); err == nil {
		t.Fatal("revoked independent query returned data")
	}
	if _, err := f.databases.MetadataForSession(ctx, f.actor, f.token, f.database, "tables", "", ""); err == nil {
		t.Fatal("revoked AI metadata returned data")
	}
	t.Log("PASS current database revocation denies query and metadata with no native-driver fallback")
}

func TestPostgresJDBCProductQueryAndAISessions(t *testing.T) {
	f := jdbcProductFixture(t)
	ctx := context.Background()
	call := func(action string, request operation.ExecutionRequest) map[string]json.RawMessage {
		t.Helper()
		request.Description = "验证隔离 PostgreSQL JDBC 产品路径"
		request.Reason = "仅对本验收数据库检查授权、只读边界和原会话事务"
		outcome, err := f.execute(ctx, action, request, func(view operation.ApprovalView) error { return f.approve(ctx, view) })
		if err != nil || outcome.Failed {
			t.Fatalf("%s failed: %s, %v", action, outcome.Data, err)
		}
		var result map[string]json.RawMessage
		if json.Unmarshal(outcome.Data, &result) != nil {
			t.Fatal("missing structured product result")
		}
		return result
	}
	query := func(sql string) dbworkspace.Result {
		t.Helper()
		data := call("query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: sql})
		var isolated, readOnly bool
		_ = json.Unmarshal(data["isolated"], &isolated)
		_ = json.Unmarshal(data["read_only"], &readOnly)
		var result dbworkspace.Result
		if !isolated || !readOnly || json.Unmarshal(data["result"], &result) != nil {
			t.Fatal("query lost isolation or READ ONLY contract")
		}
		return result
	}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		r := query("SELECT id,value FROM public.jdbc_pg_product WHERE id=1")
		if len(r.Rows) != 1 || *r.Rows[0][1] != "0" {
			t.Fatal("independent query returned unexpected committed baseline")
		}
	}
	t.Log("PASS real JDBC/SSH independent query retains native READ ONLY in all three Operation modes")
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	data := call("open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database})
	var opened operation.ExecutionSessionView
	if json.Unmarshal(data["session"], &opened) != nil || opened.ID == 0 {
		t.Fatal("execution session not opened")
	}
	f.session = opened.ID
	execute := func(sql string) map[string]json.RawMessage {
		return call("execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: sql})
	}
	execute("SET application_name='opscairn-jdbc-ai-product'")
	call("begin_transaction", operation.ExecutionRequest{SessionID: f.session})
	before := call("get_database_session_context", operation.ExecutionRequest{SessionID: f.session})
	if string(before["transaction_state"]) != `"in_transaction"` || string(before["read_only"]) != "false" {
		t.Fatal("original transaction context was not preserved")
	}
	execute("SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
	execute("UPDATE public.jdbc_pg_product SET value=7 WHERE id=1")
	if r := query("SELECT value FROM public.jdbc_pg_product WHERE id=1"); len(r.Rows) != 1 || *r.Rows[0][0] != "0" {
		t.Fatal("independent query borrowed an uncommitted execution connection")
	}
	call("commit_transaction", operation.ExecutionRequest{SessionID: f.session})
	if r := query("SELECT value FROM public.jdbc_pg_product WHERE id=1"); *r.Rows[0][0] != "7" {
		t.Fatal("acknowledged JDBC commit was not visible independently")
	}
	execute("UPDATE public.jdbc_pg_product SET value=0 WHERE id=1")
	t.Log("PASS original AI connection context, first-query transaction settings, isolated uncommitted write, commit and automatic RW statement")
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		execute("UPDATE public.jdbc_pg_product SET value=0 WHERE id=2")
	}
	t.Log("PASS Request and Help use original catalog facts, bound prepared execution and existing approval coordination")
	blocked, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT pg_catalog.pg_terminate_backend(pg_catalog.pg_backend_pid())", Description: "检查隔离查询能力边界", Reason: "确认管理函数被拒绝且不会影响原执行会话"}, nil)
	if err != nil || !blocked.Failed {
		t.Fatal("independent query accepted an uncovered administrative function")
	}
	t.Log("PASS uncovered query effects are denied without a Full-mode bypass or execute fallback")
}

func TestPostgresJDBCProductFailedTransaction(t *testing.T) {
	f := jdbcProductFixture(t)
	ctx := context.Background()
	session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	revision, _ := session.Snapshot()
	initial, revision, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT pg_catalog.pg_backend_pid()", revision)
	if err != nil || len(initial.Rows) != 1 {
		t.Fatal("original JDBC backend unavailable", err)
	}
	pid := *initial.Rows[0][0]
	_, revision, _, err = session.Apply(ctx, f.actor, f.token, "begin", "", revision)
	if err != nil {
		t.Fatal(err)
	}
	result, revision, state, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT 1/0", revision)
	if err == nil || result.ErrorCode != "22012" || state != "failed" {
		t.Fatal("native SQLSTATE or original failed transaction was lost", state, err)
	}
	if _, _, _, err := session.Apply(ctx, f.actor, f.token, "commit", "", revision); err == nil {
		t.Fatal("failed JDBC transaction was committed")
	}
	_, revision, state, err = session.Apply(ctx, f.actor, f.token, "rollback", "", revision)
	if err != nil || state != "rolled_back" {
		t.Fatal("original failed transaction did not acknowledge rollback", state, err)
	}
	revision, _ = session.Snapshot()
	result, _, _, err = session.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT pg_catalog.pg_backend_pid()", revision)
	if err != nil || len(result.Rows) != 1 || *result.Rows[0][0] != pid {
		t.Fatal("rollback replaced the original JDBC physical connection", err)
	}
	contextView, err := f.databases.GetExecutionSessionContext(ctx, f.actor, f.token, session.ID)
	if err != nil || contextView.TransactionState != "idle" || contextView.ReadOnly == nil || *contextView.ReadOnly {
		t.Fatal("JDBC context did not return to original idle RW session", err)
	}
	t.Log("PASS native22012 keeps the original AI transaction failed, commit is rejected, rollback acknowledges and the same backend resumes idle RW")
}
