package operation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func pgReturningFixture(t *testing.T) *approvalReviewFixture {
	t.Helper()
	root := os.Getenv("OPSCAIRN_PG_AI_RETURNING_DIR")
	if root == "" {
		t.Skip("requires isolated PostgreSQL JDBC AI RETURNING acceptance")
	}
	return jdbcProductFixtureAt(t, root, "/work/dev/jdbc-pg-ai-returning-", true)
}

func TestPostgresJDBCAIReturningFailures(t *testing.T) {
	for _, scenario := range []string{"commit_rejected", "full_commit_ack_lost", "request_commit_ack_lost", "manual_close_ack_lost"} {
		t.Run(scenario, func(t *testing.T) {
			f := pgReturningFixture(t)
			ctx := context.Background()
			table := "public.ai_ret_fault_" + fmt.Sprint(f.ids.NewID())
			sequence := table + "_seq"
			pgReturningObserve(t, "SET ROLE jdbc_user; CREATE TABLE "+table+"(id integer PRIMARY KEY DEFERRABLE INITIALLY DEFERRED,value integer NOT NULL); INSERT INTO "+table+" SELECT generate_series(1,600),0; CREATE SEQUENCE "+sequence)
			t.Cleanup(func() { pgReturningObserve(t, "DROP TABLE IF EXISTS "+table+"; DROP SEQUENCE IF EXISTS "+sequence) })
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
				t.Fatal(err)
			}
			call := func(action, statement string) operation.ExecutionOutcome {
				t.Helper()
				request := operation.ExecutionRequest{SessionID: f.session, SQL: statement,
					Description: "验证专属RETURNING失败路径", Reason: "未知结果不得重执行"}
				if action == "open_execution_session" {
					request.SessionID, request.Transport, request.DatabaseID = 0, "database", f.database
				}
				out, err := f.execute(ctx, action, request, func(view operation.ApprovalView) error {
					return f.approve(ctx, view)
				})
				if err != nil || out.Failed {
					t.Fatalf("fixture action failed %s %s %v", action, out.Data, err)
				}
				return out
			}
			opened := call("open_execution_session", "")
			var envelope struct {
				Session operation.ExecutionSessionView `json:"session"`
			}
			if json.Unmarshal(opened.Data, &envelope) != nil || envelope.Session.ID == 0 {
				t.Fatal("missing original fault-test session")
			}
			f.session = envelope.Session.ID
			operationCode := 5
			if scenario == "manual_close_ack_lost" {
				call("begin_transaction", "")
				call("execute_sql", "UPDATE "+table+" SET value=17 WHERE id=2")
				operationCode = 13
			}
			statement := "UPDATE " + table + " SET value=value+1 RETURNING id,(SELECT nextval('" + sequence + "')) AS execution_marker"
			if scenario == "commit_rejected" {
				statement = "UPDATE " + table + " SET id=1 WHERE id=2 RETURNING id"
			}
			if scenario == "request_commit_ack_lost" {
				if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, true); err != nil {
					t.Fatal(err)
				}
			}
			var last operation.ApprovalView
			outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: statement,
				Description: "RETURNING原生失败与应答丢失", Reason: "仅测试专属表，保持未知不重派"}, func(view operation.ApprovalView) error {
				last = view
				if scenario != "commit_rejected" && view.ReviewStatus != "reviewing" {
					marker := strings.TrimPrefix(table, "public.")
					config, _ := json.Marshal(map[string]any{"operation": operationCode, "marker": marker})
					if err := os.WriteFile(filepath.Join(os.Getenv("OPSCAIRN_PG_AI_RETURNING_DIR"), "page-fault.json"), config, 0600); err != nil {
						return err
					}
				}
				return f.approve(ctx, view)
			})
			if err != nil || !outcome.Failed {
				t.Fatal("RETURNING fault was published as successful", string(outcome.Data), err)
			}
			var payload struct {
				Result struct {
					Result dbworkspace.Result `json:"result"`
				} `json:"result"`
			}
			if json.Unmarshal(outcome.Data, &payload) != nil || len(payload.Result.Result.Rows) != 0 || !payload.Result.Result.Returning || payload.Result.Result.TransactionState == "committed" {
				t.Fatal("unconfirmed RETURNING prefix escaped", string(outcome.Data))
			}
			_ = f.execution.Decide(ctx, f.actor, f.token, f.conversation, last.ID, last.Digest, true)
			var status string
			if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=$1", last.ID).Scan(&status); err != nil || status == "pending" || status == "running" {
				t.Fatal("old operation approval became eligible again", status, err)
			}
			if scenario != "commit_rejected" {
				marker := strings.TrimPrefix(table, "public.")
				evidence, err := os.ReadFile(filepath.Join(os.Getenv("OPSCAIRN_PG_AI_RETURNING_DIR"), "dropped-"+marker+".json"))
				if err != nil || !strings.Contains(string(evidence), `"native_code": "ok"`) {
					t.Fatal("fault did not withhold a real successful native reply", err)
				}
				if pgReturningObserve(t, "SELECT last_value FROM "+sequence) != "1" {
					t.Fatal("RETURNING was replayed after uncertain response")
				}
			}
			if strings.Contains(scenario, "commit_ack_lost") {
				if pgReturningObserve(t, "SELECT count(*) FROM "+table+" WHERE value=1") != "600" {
					t.Fatal("lost successful commit was mistaken for no modification")
				}
			} else if pgReturningObserve(t, "SELECT sum(value) FROM "+table) != "0" {
				t.Fatal("failed commit or manual connection loss unexpectedly committed data")
			}
			t.Log("PASS", scenario, "no published prefix, old approval cannot reopen execution, no SQL replay")
		})
	}
}

func TestPostgresJDBCAIReturningAuthorization(t *testing.T) {
	for _, scenario := range []string{"connection_version", "revoked_browse"} {
		t.Run(scenario, func(t *testing.T) {
			f := pgReturningFixture(t)
			ctx := context.Background()
			table := "public.ai_returning_auth_" + fmt.Sprint(f.ids.NewID())
			pgReturningObserve(t, "SET ROLE jdbc_user; CREATE TABLE "+table+"(id integer PRIMARY KEY,value integer); INSERT INTO "+table+" VALUES(1,0)")
			t.Cleanup(func() { pgReturningObserve(t, "DROP TABLE IF EXISTS "+table) })
			opened, err := f.execute(ctx, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database,
				Description: "打开授权边界验收会话", Reason: "只修改专属测试表"}, func(view operation.ApprovalView) error { return f.approve(ctx, view) })
			var envelope struct {
				Session operation.ExecutionSessionView `json:"session"`
			}
			if err != nil || opened.Failed || json.Unmarshal(opened.Data, &envelope) != nil || envelope.Session.ID == 0 {
				t.Fatal("authorization fixture open failed", err)
			}
			var prepared operation.ApprovalView
			out, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: envelope.Session.ID,
				SQL: "UPDATE " + table + " SET value=1 RETURNING id", Description: "验证审批后的绑定", Reason: "连接版本及当前授权失效时不得写入"}, func(view operation.ApprovalView) error {
				prepared = view
				if scenario == "connection_version" {
					if _, err := f.db.Exec("UPDATE database_connections SET version=version+1 WHERE id=$1", f.database); err != nil {
						return err
					}
				} else {
					audit := auth.NewService(f.db, time.Hour, 4, f.ids)
					access := authz.NewService(f.db, audit, f.ids)
					if err := access.SetDatabaseGrants(ctx, f.admin, f.database, []authz.DatabaseGrant{}); err != nil {
						return err
					}
				}
				return f.approve(ctx, view)
			})
			if prepared.ID == 0 || err == nil && !out.Failed || pgReturningObserve(t, "SELECT value FROM "+table) != "0" {
				t.Fatal("stale authorization or connection version reached RETURNING execution", err)
			}
			var status string
			if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=$1", prepared.ID).Scan(&status); err != nil || status == "pending" || status == "running" || status == "succeeded" {
				t.Fatal("invalidated approval remained executable", status, err)
			}
			t.Log("PASS", scenario, "rechecked after preparation, dedicated target unchanged")
		})
	}
}

func TestPostgresJDBCAIReturningExactSQLAndTimeout(t *testing.T) {
	f := pgReturningFixture(t)
	ctx := context.Background()
	table := "public.ai_returning_exact_" + fmt.Sprint(f.ids.NewID())
	sequence := table + "_seq"
	pgReturningObserve(t, "SET ROLE jdbc_user; CREATE TABLE "+table+"(id integer PRIMARY KEY,value integer); INSERT INTO "+table+" VALUES(1,0); CREATE SEQUENCE "+sequence)
	t.Cleanup(func() { pgReturningObserve(t, "DROP TABLE IF EXISTS "+table+"; DROP SEQUENCE IF EXISTS "+sequence) })
	session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	statement := "UPDATE " + table + " SET value=1 RETURNING id"
	facts, err := session.InspectSQL(ctx, f.actor, f.token, statement)
	if err != nil || facts.Fingerprint == "" {
		t.Fatal("RETURNING facts unavailable", err)
	}
	revision, _ := session.Snapshot()
	if _, _, _, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", strings.Replace(statement, "value=1", "value=2", 1), revision, facts.Fingerprint); err == nil || pgReturningObserve(t, "SELECT value FROM "+table) != "0" {
		t.Fatal("approved SQL could be replaced")
	}
	result, revision, _, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", statement, revision, facts.Fingerprint)
	if err != nil || len(result.Rows) != 1 || pgReturningObserve(t, "SELECT value FROM "+table) != "1" {
		t.Fatal("exact RETURNING consumption failed", err)
	}
	limited, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	result, _, state, err := session.ApplyFullAccessSQL(limited, f.actor, f.token,
		"UPDATE "+table+" SET value=value+1 RETURNING id,(SELECT nextval('"+sequence+"')),pg_catalog.pg_sleep(5)", revision)
	cancel()
	if err == nil || len(result.Rows) != 0 || state != "lost" {
		t.Fatal("timed-out RETURNING exposed rows or retained the original handle", state, err)
	}
	if pgReturningObserve(t, "SELECT last_value FROM "+sequence) != "1" || pgReturningObserve(t, "SELECT value FROM "+table) != "1" {
		t.Fatal("cancelled RETURNING was replayed or its transaction committed")
	}
	revision, _ = session.Snapshot()
	if _, _, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, statement, revision); err == nil {
		t.Fatal("lost original session reconnected")
	}
	t.Log("PASS exact SQL fingerprint, real delayed RETURNING cancellation, one sequence effect, no rows/commit/reconnect/replay")
}

// The native observer is confined to the newly created fixture container. It
// is never substituted for the actor's production Operation/JDBC execution.
func pgReturningObserve(t *testing.T, sql string) string {
	t.Helper()
	output, err := exec.Command("docker", "--host=unix:///var/run/docker.sock", "exec", "opscairn-jdbc-pg-ai-target",
		"psql", "-v", "ON_ERROR_STOP=1", "-U", "fixture_admin", "-d", "jdbc_target", "-At", "-c", sql).CombinedOutput()
	if err != nil {
		t.Fatalf("owned native observation failed: %s %v", output, err)
	}
	return strings.TrimSpace(string(output))
}

func TestPostgresJDBCAIReturningProduct(t *testing.T) {
	f := pgReturningFixture(t)
	ctx := context.Background()
	table := "public.ai_returning_" + fmt.Sprint(f.ids.NewID())
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	call := func(action string, request operation.ExecutionRequest, beforeApproval func()) (map[string]json.RawMessage, int) {
		t.Helper()
		request.Description, request.Reason = "验证专属PG JDBC RETURNING", "仅对本次专属表验证一次执行与原事务"
		approved := 0
		outcome, err := f.execute(ctx, action, request, func(view operation.ApprovalView) error {
			if view.Decision == "pending" && view.ReviewStatus != "reviewing" {
				approved++
				if beforeApproval != nil {
					beforeApproval()
				}
			}
			return f.approve(ctx, view)
		})
		if err != nil || outcome.Failed || outcome.Stop {
			t.Fatalf("%s failed: %s %v", action, outcome.Data, err)
		}
		var data map[string]json.RawMessage
		if json.Unmarshal(outcome.Data, &data) != nil {
			t.Fatal("missing structured result")
		}
		return data, approved
	}
	opened, _ := call("open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database}, nil)
	var session operation.ExecutionSessionView
	if json.Unmarshal(opened["session"], &session) != nil || session.ID == 0 {
		t.Fatal("original execution session unavailable")
	}
	f.session = session.ID
	sql := func(statement string) dbworkspace.Result {
		t.Helper()
		data, _ := call("execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: statement}, nil)
		var result dbworkspace.Result
		if json.Unmarshal(data["result"], &result) != nil {
			t.Fatal("missing SQL result")
		}
		return result
	}
	sql("CREATE TABLE " + table + "(id integer PRIMARY KEY,value integer NOT NULL)")
	t.Cleanup(func() { pgReturningObserve(t, "DROP TABLE IF EXISTS "+table) })
	sql("INSERT INTO " + table + " SELECT generate_series(1,600),0")
	pid := *sql("SELECT pg_catalog.pg_backend_pid()").Rows[0][0]
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		before := pgReturningObserve(t, "SELECT value FROM "+table+" WHERE id=1")
		reviews := f.reviewer.calls.Load()
		data, approvals := call("execute_sql", operation.ExecutionRequest{SessionID: f.session,
			SQL: "UPDATE " + table + " SET value=value+1 WHERE id=1 RETURNING id,value"}, func() {
			if pgReturningObserve(t, "SELECT value FROM "+table+" WHERE id=1") != before {
				t.Fatal("RETURNING modified data before approval")
			}
		})
		var result dbworkspace.Result
		_ = json.Unmarshal(data["result"], &result)
		if !result.Returning || len(result.Rows) != 1 || result.UpdatedRows != "0" || result.CursorID != 0 || result.RereadAvailable || result.TransactionState != "committed" {
			t.Fatalf("RETURNING lost its bounded committed result contract mode=%s result=%+v", mode, result)
		}
		if mode == operation.RequestApproval && approvals != 1 || mode == operation.ApproveForMe && f.reviewer.calls.Load() <= reviews || mode == operation.FullAccess && (approvals != 0 || f.reviewer.calls.Load() != reviews) {
			t.Fatal("RETURNING changed existing mode approvals/review", mode, approvals)
		}
		if *result.Rows[0][1] != pgReturningObserve(t, "SELECT value FROM "+table+" WHERE id=1") {
			t.Fatal("acknowledged automatic result was not independently committed")
		}
	}
	t.Log("PASS Request/Help/Full original authorization and approvals; no preapproval DML; RETURNING affected total unreported")
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	large := sql("UPDATE " + table + " SET value=value+1 RETURNING id,value")
	if !large.Returning || len(large.Rows) != 100 || !large.Truncated || large.RereadAvailable || large.CursorID != 0 || large.UpdatedRows != "0" {
		t.Fatal("large RETURNING was drained, counted, or offered continuation", len(large.Rows), large)
	}
	if pgReturningObserve(t, "SELECT count(*) FROM "+table+" WHERE value>0") != "600" {
		t.Fatal("bounded result did not execute the complete DML")
	}
	if result := sql("INSERT INTO " + table + " VALUES(701,8) RETURNING id,value"); !result.Returning || len(result.Rows) != 1 {
		t.Fatal("INSERT RETURNING unavailable")
	}
	if result := sql("DELETE FROM " + table + " WHERE id=701 RETURNING id"); !result.Returning || len(result.Rows) != 1 {
		t.Fatal("DELETE RETURNING unavailable")
	}
	if result := sql("UPDATE " + table + " SET value=value+1 WHERE id=2"); result.UpdatedRows != "1" || result.Affected != 1 {
		t.Fatal("ordinary UPDATE affected count changed", result)
	}
	before := pgReturningObserve(t, "SELECT sum(value) FROM "+table)
	call("begin_transaction", operation.ExecutionRequest{SessionID: f.session}, nil)
	sql("UPDATE " + table + " SET value=90 WHERE id=2")
	manual := sql("UPDATE " + table + " SET value=value+1 RETURNING id,value")
	if len(manual.Rows) != 100 || !manual.Truncated || string(manual.TransactionState) == "committed" || pgReturningObserve(t, "SELECT sum(value) FROM "+table) != before {
		t.Fatal("manual RETURNING committed or rolled back prior operations")
	}
	if *sql("SELECT value FROM " + table + " WHERE id=2").Rows[0][0] != "91" || *sql("SELECT pg_catalog.pg_backend_pid()").Rows[0][0] != pid {
		t.Fatal("RETURNING lost original transaction state or physical session")
	}
	call("rollback_transaction", operation.ExecutionRequest{SessionID: f.session}, nil)
	if pgReturningObserve(t, "SELECT sum(value) FROM "+table) != before {
		t.Fatal("explicit rollback did not restore the original data")
	}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		denied, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database,
			SQL: "DELETE FROM " + table + " RETURNING id", Description: "验证独立查询边界", Reason: "此查询应拒绝且数据不变"}, nil)
		if err != nil || !denied.Failed || !strings.Contains(string(denied.Data), "sql_returning_unsupported") {
			t.Fatal("independent query RETURNING gate changed", mode, string(denied.Data), err)
		}
	}
	if pgReturningObserve(t, "SELECT count(*) FROM "+table) != "600" {
		t.Fatal("denied independent query modified data")
	}
	t.Log("PASS600-row DML returns100 without replay handle; INSERT/DELETE; ordinary UPDATE count; original SID/pending writes/rollback; independent query remains denied")
}
