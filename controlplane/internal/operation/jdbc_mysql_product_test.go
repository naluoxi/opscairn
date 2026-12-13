package operation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// Explicit real JDBC/SSH tests. The shared fixture controls only the Reviewer
// response; no vendor-model or browser acceptance is implied.
func mysqlJDBCProductFixture(t *testing.T) (*approvalReviewFixture, string, map[string]idgen.ID) {
	t.Helper()
	root := os.Getenv("OPSCAIRN_MYSQL_JDBC_ACCEPTANCE_DIR")
	if root == "" {
		t.Skip("requires dedicated OPSCAIRN_MYSQL_JDBC_ACCEPTANCE_DIR")
	}
	prefix := "/work/dev/jdbc-ai-mysql-"
	if strings.Contains(root, "/work/dev/jdbc-followup-") {
		prefix = "/work/dev/jdbc-followup-"
	}
	f := jdbcProductFixtureAt(t, root, prefix, true)
	var private struct {
		Connections map[string]idgen.ID `json:"connections"`
	}
	payload, err := os.ReadFile(filepath.Join(root, "private.json"))
	if err != nil || json.Unmarshal(payload, &private) != nil || len(private.Connections) != 3 {
		t.Fatal("isolated MySQL acceptance targets unavailable")
	}
	clear(payload)
	for _, database := range private.Connections {
		if _, err := f.db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,true) ON CONFLICT DO NOTHING", f.actor.ID, database); err != nil {
			t.Fatal(err)
		}
	}
	return f, root, private.Connections
}

// The root CLI is an independent fixture observer/resetter, never an application
// fallback. Passwords stay in the ignored, mode-0600 Docker env file.
func mysqlJDBCObserve(t *testing.T, root, target, statement string) string {
	t.Helper()
	client := "mysql"
	if target == "maria" {
		client = "mariadb"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", "--host=unix:///var/run/docker.sock", "exec", "--env-file", filepath.Join(root, "mysql-client.env"), "opscairn-jdbc-ai-mysql-"+target, client, "-uroot", "-N", "-B", "-e", statement).CombinedOutput()
	if err != nil {
		t.Fatalf("isolated fixture observation failed: %v; %s", err, output)
	}
	return strings.TrimSpace(string(output))
}

func mysqlJDBCProductCall(t *testing.T, f *approvalReviewFixture, action string, request operation.ExecutionRequest, emit func(operation.ApprovalView) error) map[string]json.RawMessage {
	t.Helper()
	request.Description = "验证隔离 MySQL JDBC 产品路径"
	request.Reason = "仅检查本验收库的授权、只读边界和原会话事务"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if emit == nil {
		emit = func(view operation.ApprovalView) error { return f.approve(ctx, view) }
	}
	outcome, err := f.execute(ctx, action, request, emit)
	if err != nil || outcome.Failed {
		t.Fatalf("%s failed: %s, %v", action, outcome.Data, err)
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(outcome.Data, &data) != nil {
		t.Fatal("missing structured product result")
	}
	return data
}

func mysqlJDBCProductResult(t *testing.T, data map[string]json.RawMessage) dbworkspace.Result {
	t.Helper()
	var result dbworkspace.Result
	if json.Unmarshal(data["result"], &result) != nil {
		t.Fatal("missing bounded SQL result")
	}
	return result
}

func mysqlJDBCCell(t *testing.T, result dbworkspace.Result, row, column int) string {
	t.Helper()
	if len(result.Rows) <= row || len(result.Rows[row]) <= column || result.Rows[row][column] == nil {
		t.Fatal("missing expected SQL value")
	}
	return *result.Rows[row][column]
}

func mysqlJDBCKillOwnedWorker(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var killed int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status"))
		if err != nil || !strings.Contains(string(status), fmt.Sprintf("PPid:\t%d\n", os.Getpid())) {
			continue
		}
		command, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil || !strings.Contains(string(command), "\x00"+filepath.Join(root, "worker.jar")+"\x00") {
			continue
		}
		process, err := os.FindProcess(pid)
		if err != nil || process.Kill() != nil {
			t.Fatal("failed to stop the exact test-owned JDBC worker")
		}
		killed++
	}
	if killed != 1 {
		t.Fatalf("expected exactly one test-owned MySQL JVM, found %d", killed)
	}
}

func TestMySQLJDBCProductQueryAndAIExecution(t *testing.T) {
	f, root, targets := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	audit := auth.NewService(f.db, time.Hour, 4, f.ids)
	access := authz.NewService(f.db, audit, f.ids)
	registry := aitools.New(nil, access, f.databases, operation.NewReadService(access, audit, f.databases), time.Minute)
	for _, label := range []string{"mysql84", "maria", "mysql57"} {
		t.Run(label, func(t *testing.T) {
			database := targets[label]
			mysqlJDBCObserve(t, root, label, "UPDATE acceptance.ai_counter SET value=0 WHERE id IN (1,2); UPDATE acceptance.ai_attempts SET value=0")
			reviewBefore := f.reviewer.calls.Load()
			for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
				if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
					t.Fatal(err)
				}
				data := mysqlJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: database, SQL: "SELECT `id`,`value` AS password FROM `ai_counter` WHERE `id`=1"}, nil)
				catalog := mysqlJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: database, SQL: "SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='ai_counter'"}, nil)
				if mysqlJDBCCell(t, mysqlJDBCProductResult(t, catalog), 0, 0) != "ai_counter" {
					t.Fatal("independent JDBC metadata query failed")
				}
				if string(data["isolated"]) != "true" || string(data["read_only"]) != "true" || mysqlJDBCCell(t, mysqlJDBCProductResult(t, data), 0, 1) != "0" {
					t.Fatal("independent query lost native READ ONLY or committed baseline")
				}
			}
			if f.reviewer.calls.Load() != reviewBefore {
				t.Fatal("independent query unexpectedly required Reviewer")
			}
			data := mysqlJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: database, SQL: "SELECT id,value FROM ai_counter ORDER BY id"}, nil)
			bounded := mysqlJDBCProductResult(t, data)
			if len(bounded.Rows) != dbworkspace.MaxRows || !bounded.Truncated {
				t.Fatal("independent JDBC query lost its shared row cap")
			}
			for _, statement := range []string{
				"SELECT * FROM counter_view", "SELECT * FROM generated_probe", "SELECT * FROM legacy_probe", "SELECT counted_effect()",
			} {
				outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: database, SQL: statement, Description: "核实隔离查询拒绝边界", Reason: "核对未支持的对象和函数限制"}, nil)
				if err != nil || !outcome.Failed {
					t.Fatalf("uncovered independent query accepted: %s; %v", statement, err)
				}
			}
			if mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_attempts") != "0" {
				t.Fatal("denied independent query executed the write-bearing function")
			}
			arguments, _ := json.Marshal(map[string]string{"database_id": fmt.Sprint(database), "kind": "columns", "schema": "acceptance", "table": "meta_items"})
			metadata, err := registry.Execute(ctx, f.actor, aitools.Call{Name: "get_database_schema", Arguments: arguments, SessionToken: f.token})
			var projected dbworkspace.Result
			if err != nil || json.Unmarshal(metadata.Data, &projected) != nil || len(projected.Columns) != 3 || len(projected.Rows) != 2 || strings.Contains(string(metadata.Data), "column_default") {
				t.Fatal("AI Schema lost its original projection/login-bound JDBC path", err)
			}
			if _, err := registry.Execute(ctx, f.actor, aitools.Call{Name: "get_database_schema", Arguments: arguments}); err == nil {
				t.Fatal("JDBC AI Schema accepted a missing original login")
			}
			data = mysqlJDBCProductCall(t, f, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: database}, nil)
			var opened operation.ExecutionSessionView
			if json.Unmarshal(data["session"], &opened) != nil || opened.ID == 0 {
				t.Fatal("original AI execution session not opened")
			}
			session := opened.ID
			closed := false
			defer func() {
				if !closed {
					_, _ = f.execute(ctx, "close_execution_session", operation.ExecutionRequest{SessionID: session, Description: "关闭验收连接", Reason: "清理本测试持有的物理会话"}, func(view operation.ApprovalView) error { return f.approve(ctx, view) })
				}
			}()
			execute := func(statement string, emit func(operation.ApprovalView) error) dbworkspace.Result {
				return mysqlJDBCProductResult(t, mysqlJDBCProductCall(t, f, "execute_sql", operation.ExecutionRequest{SessionID: session, SQL: statement}, emit))
			}
			original := execute("SELECT CONNECTION_ID(),@opscairn_marker:=37", nil)
			identity := mysqlJDBCCell(t, original, 0, 0)
			isolated := mysqlJDBCProductResult(t, mysqlJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: database, SQL: "SELECT CONNECTION_ID(),@opscairn_marker"}, nil))
			if mysqlJDBCCell(t, isolated, 0, 0) == identity || len(isolated.Rows[0]) != 2 || isolated.Rows[0][1] != nil {
				t.Fatal("query borrowed original connection or session variables")
			}
			fullBefore := f.reviewer.calls.Load()
			if result := execute("UPDATE ai_counter SET value=1 WHERE id=1", nil); result.Affected != 1 || result.UpdatedRows != "1" {
				t.Fatal("ordinary UPDATE lost actual native affected count")
			}
			if f.reviewer.calls.Load() != fullBefore || mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_counter WHERE id=1") != "1" {
				t.Fatal("Full execution gained review or changed native autocommit")
			}
			for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe} {
				if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
					t.Fatal(err)
				}
				var approved bool
				var advice bool
				before := f.reviewer.calls.Load()
				execute("UPDATE ai_counter SET value=value+1 WHERE id=2", func(view operation.ApprovalView) error {
					if !view.Mandatory || view.Risk != "unknown" {
						return fmt.Errorf("uncovered MySQL DML lost human capability boundary")
					}
					if view.Review != nil {
						advice = view.Review.Purpose == "advice"
					}
					if view.Decision == "pending" && view.ReviewStatus != "reviewing" {
						approved = true
					}
					return f.approve(ctx, view)
				})
				if !approved || mode == operation.ApproveForMe && (!advice || f.reviewer.calls.Load() != before+1) || mode == operation.RequestApproval && f.reviewer.calls.Load() != before {
					t.Fatal("Request/Help did not retain final human approval for uncovered DML")
				}
				outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: session, SQL: "SELECT value FROM ai_counter WHERE id=1", Description: "保留自动模式边界", Reason: "对象保护不能擅自开启RW事务"}, nil)
				if err == nil && !outcome.Failed || err != nil && operation.ExecutionErrorCode(err) != "sql_query_capability_unavailable" {
					t.Fatal("original-session automatic read changed native transaction semantics", err)
				}
				outcome, err = f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: session, SQL: "UPDATE metadata_extra.meta_other SET id=id WHERE id=1", Description: "检查明确数据库范围", Reason: "连接不为另一数据库建立工具授权"}, nil)
				if err == nil && (!outcome.Failed || !strings.Contains(string(outcome.Data), "sql_resource_scope_unavailable")) || err != nil && operation.ExecutionErrorCode(err) != "sql_resource_scope_unavailable" {
					t.Fatal("explicit other-database DML did not fail before approval/SQL dispatch", err)
				}
			}
			before := f.reviewer.calls.Load()
			read := execute("SELECT 7,CONNECTION_ID(),@opscairn_marker", nil)
			if f.reviewer.calls.Load() != before+1 || read.TransactionState != "rollback_acknowledged" || mysqlJDBCCell(t, read, 0, 1) != identity || mysqlJDBCCell(t, read, 0, 2) != "37" {
				t.Fatal("covered Help read lost original connection, automatic review or owned READ ONLY cleanup")
			}
			mysqlJDBCProductCall(t, f, "close_execution_session", operation.ExecutionRequest{SessionID: session}, nil)
			closed = true
			t.Log("PASS real SSH/TLS JDBC independent queries in three modes, bounded results/object denials, original AI session and native UPDATE count, Request/Help final approval and covered Help READ ONLY")
		})
	}
}

func TestMySQLJDBCProductOriginalTableReads(t *testing.T) {
	f, root, targets := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	for _, label := range []string{"mysql84", "maria", "mysql57"} {
		t.Run(label, func(t *testing.T) {
			mysqlJDBCObserve(t, root, label, "UPDATE acceptance.ai_counter SET value=0 WHERE id IN(1,2); CREATE OR REPLACE VIEW acceptance.effect_view AS SELECT acceptance.counted_effect() AS value; UPDATE acceptance.ai_attempts SET value=0")
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
				t.Fatal(err)
			}
			data := mysqlJDBCProductCall(t, f, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: targets[label]}, nil)
			var opened operation.ExecutionSessionView
			if json.Unmarshal(data["session"], &opened) != nil || opened.ID == 0 {
				t.Fatal("execution session not opened")
			}
			defer func() {
				_ = f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true)
				_, _ = f.execute(ctx, "close_execution_session", operation.ExecutionRequest{SessionID: opened.ID, Description: "关闭验收会话", Reason: "释放本测试的原连接"}, nil)
			}()
			execute := func(statement string, emit func(operation.ApprovalView) error) dbworkspace.Result {
				return mysqlJDBCProductResult(t, mysqlJDBCProductCall(t, f, "execute_sql", operation.ExecutionRequest{SessionID: opened.ID, SQL: statement}, emit))
			}
			identity := mysqlJDBCCell(t, execute("SELECT CONNECTION_ID(),@opscairn_marker:=73", nil), 0, 0)
			mysqlJDBCProductCall(t, f, "begin_transaction", operation.ExecutionRequest{SessionID: opened.ID}, nil)
			execute("UPDATE ai_counter SET value=7 WHERE id=1", nil)
			f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
				facts, ok := input.BackendFacts["sql"].(*dbworkspace.ExecutionSQLFacts)
				if !ok || !facts.Automatic || input.Purpose != "automatic" {
					return operation.ReviewResult{}, fmt.Errorf("table read lacks actual pinned-object evidence")
				}
				return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
			}
			for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe} {
				if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
					t.Fatal(err)
				}
				before := f.reviewer.calls.Load()
				var approved bool
				read := execute("SELECT value,CONNECTION_ID(),@opscairn_marker FROM ai_counter WHERE id=1", func(view operation.ApprovalView) error {
					if view.Mandatory || view.Risk != "low" {
						return fmt.Errorf("covered base-table read acquired an unknown capability fallback")
					}
					approved = approved || view.Decision == "pending" && view.ReviewStatus != "reviewing"
					return f.approve(ctx, view)
				})
				if mysqlJDBCCell(t, read, 0, 0) != "7" || mysqlJDBCCell(t, read, 0, 1) != identity || mysqlJDBCCell(t, read, 0, 2) != "73" {
					t.Fatal("read moved away from the original connection or pending data")
				}
				if mode == operation.RequestApproval && (!approved || f.reviewer.calls.Load() != before) || mode == operation.ApproveForMe && (approved || f.reviewer.calls.Load() != before+1) {
					t.Fatal("Request/Help table read did not follow existing covered-read approval rules")
				}
				if mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_counter WHERE id=1") != "0" {
					t.Fatal("table inspection or read committed the original pending write")
				}
				for _, statement := range []string{"SELECT * FROM effect_view", "SELECT * FROM generated_probe", "SELECT * FROM legacy_probe", "SELECT counted_effect()"} {
					outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: opened.ID, SQL: statement, Description: "核实原会话对象保护", Reason: "未覆盖对象不得因读取原事务而放开"}, nil)
					if err == nil && !outcome.Failed {
						t.Fatal("uncovered original-session object executed", statement)
					}
				}
			}
			if mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_attempts") != "0" {
				t.Fatal("view/function refusal evaluated a hidden persistent effect")
			}
			func() {
				other, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, targets[label])
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
				if mysqlJDBCCell(t, execute("SELECT value FROM ai_counter WHERE id=1", nil), 0, 0) != "7" {
					t.Fatal("original metadata protection unexpectedly needed a third connection")
				}
			}()
			if mysqlJDBCCell(t, execute("SELECT value FROM ai_counter WHERE id=1", nil), 0, 0) != "7" {
				t.Fatal("second-session cleanup changed the original pending transaction")
			}
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
				t.Fatal(err)
			}
			mysqlJDBCProductCall(t, f, "rollback_transaction", operation.ExecutionRequest{SessionID: opened.ID}, nil)
			execute("CREATE TEMPORARY TABLE ai_counter(id int,value int)", nil)
			execute("INSERT INTO ai_counter VALUES(1,88)", nil)
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, true); err != nil {
				t.Fatal(err)
			}
			outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: opened.ID, SQL: "SELECT * FROM ai_counter", Description: "检查临时对象遮蔽", Reason: "不能用永久表事实放行同名临时表"}, nil)
			if err == nil && !outcome.Failed || err != nil && operation.ExecutionErrorCode(err) != "sql_query_capability_unavailable" {
				t.Fatal("permanent object proof admitted an original temporary table", err)
			}
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
				t.Fatal(err)
			}
			if mysqlJDBCCell(t, execute("SELECT value FROM ai_counter WHERE id=1", nil), 0, 0) != "88" {
				t.Fatal("refusal changed the original temporary table/session")
			}
			execute("DROP TEMPORARY TABLE ai_counter", nil)
			mysqlJDBCProductCall(t, f, "close_execution_session", operation.ExecutionRequest{SessionID: opened.ID}, nil)
			mysqlJDBCObserve(t, root, label, "REVOKE CREATE TEMPORARY TABLES ON acceptance.* FROM 'jdbc_user'@'%'")
			defer mysqlJDBCObserve(t, root, label, "GRANT CREATE TEMPORARY TABLES ON acceptance.* TO 'jdbc_user'@'%'")
			data = mysqlJDBCProductCall(t, f, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: targets[label]}, nil)
			if json.Unmarshal(data["session"], &opened) != nil || opened.ID == 0 {
				t.Fatal("explicit least-privilege session not opened")
			}
			identity = mysqlJDBCCell(t, execute("SELECT CONNECTION_ID()", nil), 0, 0)
			mysqlJDBCProductCall(t, f, "begin_transaction", operation.ExecutionRequest{SessionID: opened.ID}, nil)
			execute("UPDATE ai_counter SET value=6 WHERE id=2", nil)
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.ApproveForMe, true); err != nil {
				t.Fatal(err)
			}
			outcome, err = f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: opened.ID, SQL: "SELECT value FROM ai_counter WHERE id=1", Description: "检查保护能力不可用", Reason: "不增加账号权限或绕过实际保护"}, nil)
			if err == nil && !outcome.Failed || err != nil && operation.ExecutionErrorCode(err) != "sql_query_capability_unavailable" {
				t.Fatal("missing temporary-table privilege weakened original read protection", err)
			}
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
				t.Fatal(err)
			}
			if mysqlJDBCCell(t, execute("SELECT CONNECTION_ID()", nil), 0, 0) != identity {
				t.Fatal("unsupported read replaced the original physical connection")
			}
			if mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_counter WHERE id=2") != "0" {
				t.Fatal("missing-privilege refusal committed the original pending write")
			}
			t.Log("PASS Request and Help read original pending data with actual MDL proof, retain transaction/session identity, refuse unsafe objects and temporary shadowing, and fail closed without CREATE TEMPORARY TABLES")
		})
	}
}

func TestMySQLJDBCOriginalReadDefinitionBinding(t *testing.T) {
	f, root, _ := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	mysqlJDBCObserve(t, root, "mysql84", "DROP TABLE IF EXISTS acceptance.read_binding; CREATE TABLE acceptance.read_binding(id int AUTO_INCREMENT PRIMARY KEY,value int); INSERT INTO acceptance.read_binding(value) VALUES(1)")
	session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	statement := "SELECT * FROM read_binding ORDER BY id"
	revision, _ := session.Snapshot()
	_, revision, _, err = session.Apply(ctx, f.actor, f.token, "begin", "", revision)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := session.InspectSQL(ctx, f.actor, f.token, statement)
	if err != nil || !facts.Automatic {
		t.Fatal("base-table inspection failed", err)
	}
	mysqlJDBCObserve(t, root, "mysql84", "INSERT INTO acceptance.read_binding(value) VALUES(2)")
	result, revision, _, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", statement, revision, facts.Fingerprint)
	// A metadata-only inspection must not establish the read view before the
	// first application SELECT. New committed rows remain visible here.
	if err != nil || len(result.Rows) != 2 {
		t.Fatal("metadata inspection consumed the first application read view or changed stable object protection", err)
	}
	facts, err = session.InspectSQL(ctx, f.actor, f.token, statement)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := session.Apply(ctx, f.actor, f.token, "rollback", "", revision); err != nil {
		t.Fatal(err)
	}
	mysqlJDBCObserve(t, root, "mysql84", "ALTER TABLE acceptance.read_binding ADD COLUMN changed_after_review int")
	revision, _ = session.Snapshot()
	_, revision, _, err = session.Apply(ctx, f.actor, f.token, "begin", "", revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", statement, revision, facts.Fingerprint); err == nil {
		t.Fatal("changed table definition consumed old approved facts")
	}
	_, state := session.Snapshot()
	if state != "transaction" {
		t.Fatal("definition mismatch lost the usable original connection")
	}
	t.Log("PASS manual-transaction read fingerprint survives data/AUTO_INCREMENT changes, old proof cannot cross explicit transaction end/reopen and DDL, original session retained")
}

func TestMySQLJDBCCatalogChecksPreserveReadViews(t *testing.T) {
	f, root, targets := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	for _, label := range []string{"mysql84", "maria", "mysql57"} {
		for _, existing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/existing_view_%t", label, existing), func(t *testing.T) {
				mysqlJDBCObserve(t, root, label, "DROP TABLE IF EXISTS acceptance.read_snapshot; CREATE TABLE acceptance.read_snapshot(id int PRIMARY KEY,value int); INSERT INTO acceptance.read_snapshot VALUES(1,1)")
				session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, targets[label])
				if err != nil {
					t.Fatal(err)
				}
				defer session.Close()
				revision, _ := session.Snapshot()
				_, revision, _, err = session.Apply(ctx, f.actor, f.token, "begin", "", revision)
				if err != nil {
					t.Fatal(err)
				}
				if existing {
					_, revision, _, err = session.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT count(*) FROM read_snapshot", revision)
					if err != nil {
						t.Fatal(err)
					}
				}
				statement := "SELECT id,value FROM read_snapshot ORDER BY id"
				facts, err := session.InspectSQL(ctx, f.actor, f.token, statement)
				if err != nil || !facts.Automatic {
					t.Fatal("pinned descriptor inspection failed", err)
				}
				mysqlJDBCObserve(t, root, label, "INSERT INTO acceptance.read_snapshot VALUES(2,2)")
				result, _, state, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", statement, revision, facts.Fingerprint)
				want := 2
				if existing {
					want = 1
				}
				if err != nil || len(result.Rows) != want || state != "transaction" {
					t.Fatalf("original read view was consumed/reset: existing=%t rows=%d state=%s err=%v", existing, len(result.Rows), state, err)
				}
				t.Log("PASS descriptor checks neither establish a first application read view nor replace an existing original read view")
			})
		}
	}
}

func TestMySQLJDBCOriginalReadCancellationAndWorkerLoss(t *testing.T) {
	f, root, _ := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	oldIsolation := mysqlJDBCObserve(t, root, "mysql84", "SELECT @@GLOBAL.transaction_isolation")
	if oldIsolation != "REPEATABLE-READ" && oldIsolation != "READ-COMMITTED" && oldIsolation != "SERIALIZABLE" {
		t.Fatal("unexpected isolated fixture isolation")
	}
	// A fixture-only SERIALIZABLE default makes this ordinary SELECT wait on
	// another transaction's row lock; product defaults/commit modes are unchanged.
	mysqlJDBCObserve(t, root, "mysql84", "SET GLOBAL transaction_isolation='SERIALIZABLE'")
	defer mysqlJDBCObserve(t, root, "mysql84", "SET GLOBAL transaction_isolation='"+oldIsolation+"'")
	var private struct {
		Password string `json:"admin_password"`
	}
	payload, err := os.ReadFile(filepath.Join(root, "private.json"))
	if err != nil || json.Unmarshal(payload, &private) != nil {
		t.Fatal("isolated fixture admin unavailable")
	}
	clear(payload)
	audit := auth.NewService(f.db, time.Hour, 4, f.ids)
	_, adminToken, err := audit.Authenticate(ctx, "admin", private.Password)
	if err != nil {
		t.Fatal("isolated admin authentication failed")
	}
	for _, failure := range []string{"cancel", "worker_loss"} {
		t.Run(failure, func(t *testing.T) {
			mysqlJDBCObserve(t, root, "mysql84", "UPDATE acceptance.ai_counter SET value=0 WHERE id IN(1,2)")
			original, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
			if err != nil {
				t.Fatal(err)
			}
			defer original.Close()
			locker, err := f.databases.OpenExecutionSession(ctx, f.admin, adminToken, f.database)
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Close()
			revision, _ := original.Snapshot()
			identity, revision, _, err := original.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT CONNECTION_ID()", revision)
			if err != nil {
				t.Fatal(err)
			}
			connection := mysqlJDBCCell(t, identity, 0, 0)
			if _, err := strconv.ParseUint(connection, 10, 64); err != nil {
				t.Fatal("invalid original connection identity")
			}
			_, revision, _, err = original.Apply(ctx, f.actor, f.token, "begin", "", revision)
			if err != nil {
				t.Fatal(err)
			}
			_, revision, _, err = original.ApplyFullAccessSQL(ctx, f.actor, f.token, "UPDATE ai_counter SET value=9 WHERE id=2", revision)
			if err != nil {
				t.Fatal(err)
			}
			lockRevision, _ := locker.Snapshot()
			_, lockRevision, _, err = locker.Apply(ctx, f.admin, adminToken, "begin", "", lockRevision)
			if err != nil {
				t.Fatal(err)
			}
			_, lockRevision, _, err = locker.ApplyFullAccessSQL(ctx, f.admin, adminToken, "UPDATE ai_counter SET value=77 WHERE id=1", lockRevision)
			if err != nil {
				t.Fatal(err)
			}
			statement := "SELECT /* guard_" + failure + " */ value FROM ai_counter WHERE id=1"
			facts, err := original.InspectSQL(ctx, f.actor, f.token, statement)
			if err != nil || !facts.Automatic {
				t.Fatal("original guarded read could not be inspected", err)
			}
			run, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, _, _, err := original.ApplyWithSQLFacts(run, f.actor, f.token, "execute", statement, revision, facts.Fingerprint)
				done <- err
			}()
			deadline := time.Now().Add(4 * time.Second)
			for {
				active := mysqlJDBCObserve(t, root, "mysql84", "SELECT COALESCE(INFO,'') FROM information_schema.PROCESSLIST WHERE ID="+connection)
				if strings.Contains(active, "guard_"+failure) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("guarded original SELECT never reached its deliberate row-lock wait")
				}
				time.Sleep(25 * time.Millisecond)
			}
			if failure == "cancel" {
				cancel()
			} else {
				mysqlJDBCKillOwnedWorker(t, root)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("interrupted guarded read reported success")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("interrupted guarded read did not finish")
			}
			_, state := original.Snapshot()
			if state != "lost" {
				t.Fatal("interrupted original table-read handle remained reusable")
			}
			if failure == "cancel" {
				result, next, _, err := locker.ApplyFullAccessSQL(ctx, f.admin, adminToken, "SELECT value FROM ai_counter WHERE id=1", lockRevision)
				if err != nil || mysqlJDBCCell(t, result, 0, 0) != "77" {
					t.Fatal("guarded-read cancellation affected the other original session", err)
				}
				if _, _, _, err := locker.Apply(ctx, f.admin, adminToken, "rollback", "", next); err != nil {
					t.Fatal(err)
				}
			}
			original.Close()
			locker.Close()
			if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_counter WHERE id IN(1,2) ORDER BY id") != "0\n0" {
				t.Fatal("read protection cleanup committed a pending fixture write")
			}
			mysqlJDBCObserve(t, root, "mysql84", "SET lock_wait_timeout=1; ALTER TABLE acceptance.ai_counter ADD COLUMN guard_cleanup int; ALTER TABLE acceptance.ai_counter DROP COLUMN guard_cleanup")
			t.Log("PASS actual guarded SELECT interrupted after dispatch, old handle lost without replay, no implicit commit of pending fixture writes, and metadata locks released")
		})
	}
}

func TestMySQLJDBCProductNativeTransactionSemantics(t *testing.T) {
	f, root, _ := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	mysqlJDBCObserve(t, root, "mysql84", "UPDATE acceptance.ai_counter SET value=0 WHERE id=1; DROP TABLE IF EXISTS acceptance.ai_implicit_commit")
	session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	revision, _ := session.Snapshot()
	execute := func(statement string) dbworkspace.Result {
		t.Helper()
		result, next, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, statement, revision)
		revision = next
		if err != nil {
			t.Fatalf("original session SQL failed: %s; %v", statement, err)
		}
		return result
	}
	lifecycle := func(action, expected string) {
		t.Helper()
		_, next, state, err := session.Apply(ctx, f.actor, f.token, action, "", revision)
		if err != nil || state != expected {
			t.Fatalf("%s state=%s err=%v", action, state, err)
		}
		revision, _ = session.Snapshot()
		if next > revision {
			t.Fatal("revision moved backwards")
		}
	}
	identity := mysqlJDBCCell(t, execute("SELECT CONNECTION_ID()"), 0, 0)
	lifecycle("begin", "transaction")
	execute("UPDATE ai_counter SET value=7 WHERE id=1")
	if facts, err := session.InspectSQL(ctx, f.actor, f.token, "SELECT value FROM ai_counter WHERE id=1"); err != nil || !facts.Automatic {
		t.Fatal("protected Request/Help table read could not inspect the original write transaction", err)
	}
	if mysqlJDBCCell(t, execute("SELECT value FROM ai_counter WHERE id=1"), 0, 0) != "7" || mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_counter WHERE id=1") != "0" {
		t.Fatal("original transaction or independent observer isolation was lost")
	}
	view, err := f.databases.GetExecutionSessionContext(ctx, f.actor, f.token, session.ID)
	if err != nil || view.State != "active" || view.TransactionState != "in_transaction" || view.ReadOnly != nil || view.IsolationLevel != "" {
		t.Fatal("MySQL context lost native IN_TRANS or invented isolation/read-only facts", err)
	}
	lifecycle("commit", "commit_acknowledged")
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_counter WHERE id=1") != "7" {
		t.Fatal("acknowledged commit not visible independently")
	}
	lifecycle("begin", "transaction")
	execute("UPDATE ai_counter SET value=8 WHERE id=1")
	lifecycle("rollback", "rollback_acknowledged")
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_counter WHERE id=1") != "7" {
		t.Fatal("transactional rollback changed the committed baseline")
	}
	lifecycle("begin", "transaction")
	execute("UPDATE ai_counter SET value=10 WHERE id=1")
	execute("CREATE TABLE ai_implicit_commit(id int)")
	execute("UPDATE ai_counter SET value=11 WHERE id=1")
	lifecycle("rollback", "rollback_acknowledged")
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_counter WHERE id=1") != "10" {
		t.Fatal("DDL implicit commit was hidden or whole-batch rollback was invented")
	}
	lifecycle("begin", "transaction")
	execute("UPDATE ai_counter SET value=12 WHERE id=1")
	result, next, state, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "CREATE TABLE ai_implicit_commit(id int)", revision)
	revision = next
	if err == nil || result.ErrorCode != "MYSQL-1050" || state != "transaction" {
		t.Fatal("failed DDL lost native diagnostic or invented PG failed-transaction state", state, err)
	}
	lifecycle("rollback", "rollback_acknowledged")
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_counter WHERE id=1") != "12" {
		t.Fatal("failed DDL's pre-execution implicit commit was hidden")
	}
	result, next, state, err = session.ApplyFullAccessSQL(ctx, f.actor, f.token, "INSERT INTO ai_counter(id,value) VALUES(1,99)", revision)
	revision = next
	if err == nil || result.ErrorCode != "MYSQL-1062" || state != "active" {
		t.Fatal("native duplicate key error lost known same-session outcome", state, err)
	}
	if mysqlJDBCCell(t, execute("SELECT CONNECTION_ID()"), 0, 0) != identity {
		t.Fatal("native SQL error replaced the original physical connection")
	}
	bounded := execute("SELECT id FROM ai_counter ORDER BY id; UPDATE ai_counter SET value=13 WHERE id=1")
	if !bounded.Truncated || len(bounded.ResultSets) != 2 || !bounded.ResultSets[0].Truncated || bounded.UpdatedRows != "1" {
		t.Fatal("mixed batch lost earlier truncation or actual UPDATE statistics")
	}
	statement := "UPDATE ai_counter SET value=14 WHERE id=1"
	facts, err := session.InspectSQL(ctx, f.actor, f.token, statement)
	if err != nil || facts.Automatic || facts.Superuser != nil {
		t.Fatal("uncovered MySQL SQL or unknown superuser status was presented as proven", err)
	}
	same, err := session.InspectSQL(ctx, f.actor, f.token, statement)
	if err != nil || same.Fingerprint != facts.Fingerprint {
		t.Fatal("same original-connection facts did not have a stable fingerprint", err)
	}
	if _, _, _, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", "UPDATE ai_counter SET value=15 WHERE id=1", revision, facts.Fingerprint); err == nil {
		t.Fatal("sealed MySQL facts authorized substituted SQL")
	}
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_counter WHERE id=1") != "13" {
		t.Fatal("substituted SQL reached the database")
	}
	t.Log("PASS original physical connection, native pending writes/commit/rollback, DDL and failed-DDL implicit commits, acknowledgement-only outcomes and native SQL errors without PG failed state")
}

func TestMySQLJDBCProductWorkerLossAndOpenVersion(t *testing.T) {
	f, root, _ := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	mysqlJDBCObserve(t, root, "mysql84", "UPDATE acceptance.ai_attempts SET value=0; UPDATE acceptance.ai_counter SET value=0 WHERE id=1")
	session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	revision, _ := session.Snapshot()
	_, revision, _, err = session.Apply(ctx, f.actor, f.token, "begin", "", revision)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = session.ApplyFullAccessSQL(ctx, f.actor, f.token, "UPDATE ai_counter SET value=99 WHERE id=1", revision)
	if err != nil {
		t.Fatal(err)
	}
	mysqlJDBCKillOwnedWorker(t, root)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var state string
		revision, state = session.Snapshot()
		if state == "lost" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker death did not lose the original handle")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, _, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT counted_effect()", revision); err == nil {
		t.Fatal("dead worker silently reconnected the original session")
	}
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_attempts; SELECT value FROM acceptance.ai_counter WHERE id=1") != "0\n0" {
		t.Fatal("dead worker replayed SQL or committed the old pending write")
	}
	session.Close()
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	var changed bool
	outcome, err := f.execute(ctx, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database, Description: "检查建连版本绑定", Reason: "封存后变化的连接不能按旧方言继续打开"}, func(operation.ApprovalView) error {
		if !changed {
			_, err := f.db.Exec("UPDATE database_connections SET version=version+1 WHERE id=$1", f.database)
			changed = true
			return err
		}
		return nil
	})
	if err == nil && !outcome.Failed {
		t.Fatal("open consumed a changed saved engine/connection version")
	}
	t.Log("PASS exact test-owned JVM death loses the original handle without replay, native pending write is discarded, and a changed connection version prevents Operation open dispatch")
}

func TestMySQLJDBCProductCancellationAndAuthorization(t *testing.T) {
	f, root, _ := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	mysqlJDBCObserve(t, root, "mysql84", "UPDATE acceptance.ai_attempts SET value=0")
	original, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	other, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	revision, _ := original.Snapshot()
	short, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	_, _, _, err = original.ApplyFullAccessSQL(short, f.actor, f.token, "SELECT counted_effect(),SLEEP(5)", revision)
	cancel()
	if err == nil {
		t.Fatal("timed-out JDBC operation reported success")
	}
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_attempts") != "1" {
		t.Fatal("cancelled write-bearing function was replayed or did not reach its counted effect")
	}
	revision, state := original.Snapshot()
	if state != "lost" {
		t.Fatal("timed-out original handle remained reusable")
	}
	if _, _, _, err := original.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT counted_effect()", revision); err == nil {
		t.Fatal("lost handle silently reconnected")
	}
	if mysqlJDBCObserve(t, root, "mysql84", "SELECT value FROM acceptance.ai_attempts") != "1" {
		t.Fatal("lost handle retried a non-idempotent statement")
	}
	revision, _ = other.Snapshot()
	result, _, _, err := other.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT 77", revision)
	if err != nil || mysqlJDBCCell(t, result, 0, 0) != "77" {
		t.Fatal("cancellation affected a different original session", err)
	}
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
	if _, err := f.databases.Prepare(ctx, f.actor, f.token, f.database, "SELECT 1", true); err == nil {
		t.Fatal("browse-only AI grant became a manual SQL execution grant")
	}
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version+1, "SELECT 1"); err == nil {
		t.Fatal("stale resource version accepted an independent query")
	}
	audit := auth.NewService(f.db, time.Hour, 4, f.ids)
	access := authz.NewService(f.db, audit, f.ids)
	if err := access.SetDatabaseGrants(ctx, f.admin, f.database, []authz.DatabaseGrant{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "SELECT 1"); err == nil {
		t.Fatal("revoked independent query returned data")
	}
	if _, _, _, err := other.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT 1", revision); err == nil {
		t.Fatal("revoked execution session remained authorized")
	}
	t.Log("PASS exact-session cancellation, persistent counted effect exactly once, lost handle without reconnect/replay, other session survival, version binding, manual grant separation and current ACL revocation")
}

func TestPostgresJDBCSharedAdapterRegression(t *testing.T) {
	f, root, _ := mysqlJDBCProductFixture(t)
	var private struct {
		Database idgen.ID `json:"pg_connection_id"`
	}
	payload, err := os.ReadFile(filepath.Join(root, "private.json"))
	if err != nil || json.Unmarshal(payload, &private) != nil || private.Database <= 0 {
		t.Fatal("separate PostgreSQL regression target unavailable")
	}
	clear(payload)
	f.database = private.Database
	if _, err := f.db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,true)", f.actor.ID, f.database); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	data := mysqlJDBCProductCall(t, f, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database}, nil)
	var opened operation.ExecutionSessionView
	if json.Unmarshal(data["session"], &opened) != nil || opened.ID == 0 {
		t.Fatal("shared adapter lost PG execution open")
	}
	execute := func(statement string) dbworkspace.Result {
		return mysqlJDBCProductResult(t, mysqlJDBCProductCall(t, f, "execute_sql", operation.ExecutionRequest{SessionID: opened.ID, SQL: statement}, nil))
	}
	query := func(statement string) dbworkspace.Result {
		return mysqlJDBCProductResult(t, mysqlJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: statement}, nil))
	}
	execute("UPDATE public.jdbc_pg_product SET value=0 WHERE id=1")
	if mysqlJDBCCell(t, query("SHOW transaction_read_only"), 0, 0) != "on" {
		t.Fatal("shared connector lost PostgreSQL native READ ONLY")
	}
	mysqlJDBCProductCall(t, f, "begin_transaction", operation.ExecutionRequest{SessionID: opened.ID}, nil)
	execute("UPDATE public.jdbc_pg_product SET value=7 WHERE id=1")
	if mysqlJDBCCell(t, query("SELECT value FROM public.jdbc_pg_product WHERE id=1"), 0, 0) != "0" {
		t.Fatal("shared connector borrowed PostgreSQL's pending transaction")
	}
	mysqlJDBCProductCall(t, f, "commit_transaction", operation.ExecutionRequest{SessionID: opened.ID}, nil)
	if mysqlJDBCCell(t, query("SELECT value FROM public.jdbc_pg_product WHERE id=1"), 0, 0) != "7" {
		t.Fatal("shared connector lost PostgreSQL commit")
	}
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		facts, ok := input.BackendFacts["sql"].(*dbworkspace.ExecutionSQLFacts)
		if !ok || facts.Superuser == nil || *facts.Superuser || !facts.Automatic || input.Purpose != "automatic" {
			return operation.ReviewResult{}, fmt.Errorf("PG catalog facts or actual non-superuser status changed")
		}
		return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
	}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		result := execute("UPDATE public.jdbc_pg_product SET value=8 WHERE id=1")
		if result.UpdatedRows != "1" {
			t.Fatal("shared facts lost ordinary PG UPDATE count")
		}
	}
	if f.reviewer.calls.Load() != 1 {
		t.Fatal("PostgreSQL Help lost its covered automatic-review path")
	}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"execute_sql", "query_sql"} {
			request := operation.ExecutionRequest{SQL: "UPDATE public.jdbc_pg_product SET value=99 WHERE id=1 RETURNING id", Description: "保留 PG 临时拦截", Reason: "继续其它数据库工作不得放开 RETURNING"}
			if action == "execute_sql" {
				request.SessionID = opened.ID
			} else {
				request.DatabaseID = f.database
			}
			outcome, err := f.execute(ctx, action, request, nil)
			if err != nil || !outcome.Failed || !strings.Contains(string(outcome.Data), "sql_returning_unsupported") {
				t.Fatal("shared engine admission reopened PostgreSQL RETURNING", err)
			}
		}
	}
	if mysqlJDBCCell(t, query("SELECT value FROM public.jdbc_pg_product WHERE id=1"), 0, 0) != "8" || mysqlJDBCCell(t, execute("SELECT 'RETURNING' /* RETURNING */"), 0, 0) != "RETURNING" {
		t.Fatal("PG RETURNING gate wrote data or rejected ordinary text")
	}
	mysqlJDBCProductCall(t, f, "close_execution_session", operation.ExecutionRequest{SessionID: opened.ID}, nil)
	t.Log("PASS shared adapter retains actual PostgreSQL READ ONLY, original transaction/commit, Request/Help catalog facts and UPDATE counts, and RETURNING pre-execution denial in all three modes")
}
