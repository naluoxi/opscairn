package operation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestMySQLJDBCProductContextTool(t *testing.T) {
	f, _, targets := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"mysql84", "maria", "mysql57"} {
		t.Run(label, func(t *testing.T) {
			data := mysqlJDBCProductCall(t, f, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: targets[label]}, nil)
			var opened operation.ExecutionSessionView
			if err := json.Unmarshal(data["session"], &opened); err != nil || opened.ID == 0 {
				t.Fatal("missing original operation session", err)
			}
			call := func(action, sql string) map[string]json.RawMessage {
				return mysqlJDBCProductCall(t, f, action, operation.ExecutionRequest{SessionID: opened.ID, SQL: sql}, nil)
			}
			observe := func(state string) {
				t.Helper()
				data := call("get_database_session_context", "")
				if string(data["transaction_state"]) != `"`+state+`"` || string(data["read_only"]) != "null" || string(data["isolation_level"]) != "null" {
					t.Fatal("native context did not reach the original tool contract")
				}
			}
			observe("idle")
			call("begin_transaction", "")
			call("execute_sql", "SELECT id FROM ai_counter WHERE id=1")
			observe("in_transaction")
			call("rollback_transaction", "")
			observe("idle")
			call("close_execution_session", "")
		})
	}
}

func TestMySQLJDBCProductNativeState(t *testing.T) {
	f, root, targets := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	for _, label := range []string{"mysql84", "maria", "mysql57"} {
		t.Run(label, func(t *testing.T) {
			mysqlJDBCObserve(t, root, label, "UPDATE acceptance.ai_counter SET value=0 WHERE id=1; DROP TABLE IF EXISTS acceptance.native_state_ddl")
			session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, targets[label])
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			observe := func(expected string) {
				t.Helper()
				revision, mode := session.Snapshot()
				view, err := f.databases.GetExecutionSessionContext(ctx, f.actor, f.token, session.ID)
				after, afterMode := session.Snapshot()
				if err != nil || view.State != "active" || view.TransactionState != expected || view.ReadOnly != nil || view.IsolationLevel != "" || revision != after || mode != afterMode {
					t.Fatalf("native context lost state, changed managed revision/mode or invented settings: %+v, %v", view, err)
				}
			}
			execute := func(statement, expected string) dbworkspace.Result {
				t.Helper()
				revision, _ := session.Snapshot()
				result, _, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, statement, revision)
				if err != nil || result.TransactionState != expected {
					t.Fatalf("SQL native state=%s want=%s, error=%v", result.TransactionState, expected, err)
				}
				return result
			}
			lifecycle := func(action string) {
				t.Helper()
				revision, _ := session.Snapshot()
				if _, _, _, err := session.Apply(ctx, f.actor, f.token, action, "", revision); err != nil {
					t.Fatal(err)
				}
			}
			observe("idle")
			identity := mysqlJDBCCell(t, execute("SELECT CONNECTION_ID()", "idle"), 0, 0)
			lifecycle("begin")
			observe("idle") // autocommit=0 alone does not open a native transaction.
			execute("UPDATE ai_counter SET value=7 WHERE id=1", "active")
			observe("in_transaction")
			if mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_counter WHERE id=1") != "0" {
				t.Fatal("native observation committed the pending write")
			}
			execute("CREATE TABLE native_state_ddl(id int)", "idle")
			observe("idle")
			if _, mode := session.Snapshot(); mode != "transaction" || mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_counter WHERE id=1") != "7" {
				t.Fatal("DDL hid its implicit commit or changed managed manual mode")
			}
			execute("UPDATE ai_counter SET value=8 WHERE id=1", "active")
			revision, _ := session.Snapshot()
			failed, _, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "CREATE TABLE native_state_ddl(id int)", revision)
			if err == nil || failed.ErrorCode != "MYSQL-1050" || failed.TransactionState != "unknown" {
				t.Fatal("failed SQL reused stale status instead of unknown", err, failed.ErrorCode, failed.TransactionState)
			}
			observe("idle") // Successful fixed facts refresh the post-error status.
			lifecycle("rollback")
			if mysqlJDBCObserve(t, root, label, "SELECT value FROM acceptance.ai_counter WHERE id=1") != "8" {
				t.Fatal("failed DDL's implicit commit was hidden")
			}
			lifecycle("begin")
			mysqlJDBCObserve(t, root, label, "UPDATE acceptance.ai_counter SET value=20 WHERE id=1")
			observe("idle")
			if mysqlJDBCCell(t, execute("SELECT value FROM ai_counter WHERE id=1", "active"), 0, 0) != "20" {
				t.Fatal("context established the first repeatable-read snapshot")
			}
			mysqlJDBCObserve(t, root, label, "UPDATE acceptance.ai_counter SET value=21 WHERE id=1")
			observe("in_transaction")
			if mysqlJDBCCell(t, execute("SELECT value FROM ai_counter WHERE id=1", "active"), 0, 0) != "20" || mysqlJDBCCell(t, execute("SELECT CONNECTION_ID()", "active"), 0, 0) != identity {
				t.Fatal("context reset the existing snapshot or original physical connection")
			}
			lifecycle("rollback")
			observe("idle")
			t.Log("PASS idle/manual-mode distinction, native DML/DDL state, unknown error status then refreshed context, original SID/revision and first/existing read snapshots")
		})
	}
}

func TestMySQLJDBCProductDeadlockNativeState(t *testing.T) {
	f, root, _ := mysqlJDBCProductFixture(t)
	ctx := context.Background()
	left, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	right, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close()
	run := func(s *dbworkspace.ExecutionSession, sql string) (dbworkspace.Result, error) {
		revision, _ := s.Snapshot()
		result, _, _, err := s.ApplyFullAccessSQL(ctx, f.actor, f.token, sql, revision)
		return result, err
	}
	var leftID string
	for index, session := range []*dbworkspace.ExecutionSession{left, right} {
		result, err := run(session, "SELECT CONNECTION_ID()")
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			leftID = mysqlJDBCCell(t, result, 0, 0)
		}
		revision, _ := session.Snapshot()
		if _, _, _, err := session.Apply(ctx, f.actor, f.token, "begin", "", revision); err != nil {
			t.Fatal(err)
		}
		if _, err := run(session, fmt.Sprintf("UPDATE ai_counter SET value=value+1 WHERE id=%d", index+1)); err != nil {
			t.Fatal(err)
		}
	}
	type outcome struct {
		result dbworkspace.Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := run(left, "UPDATE ai_counter SET value=value+1 WHERE id=2")
		done <- outcome{result, err}
	}()
	deadline := time.Now().Add(8 * time.Second)
	for mysqlJDBCObserve(t, root, "mysql84", "SELECT COUNT(*) FROM information_schema.innodb_trx WHERE trx_mysql_thread_id="+leftID+" AND trx_state='LOCK WAIT'") != "1" {
		if time.Now().After(deadline) {
			t.Fatal("owned deadlock participant did not enter lock wait")
		}
		time.Sleep(50 * time.Millisecond)
	}
	rightResult, rightErr := run(right, "UPDATE ai_counter SET value=value+1 WHERE id=1")
	leftResult := <-done
	victims := 0
	for index, result := range []outcome{leftResult, {rightResult, rightErr}} {
		session := []*dbworkspace.ExecutionSession{left, right}[index]
		expected := "in_transaction"
		if result.err != nil {
			if result.result.ErrorCode != "MYSQL-1213" || result.result.TransactionState != "unknown" {
				t.Fatal("unexpected deadlock outcome", result.err, result.result.ErrorCode, result.result.TransactionState)
			}
			victims++
			expected = "idle"
		}
		view, err := f.databases.GetExecutionSessionContext(ctx, f.actor, f.token, session.ID)
		if err != nil || view.TransactionState != expected {
			t.Fatal("deadlock victim retained pre-error native status", view, err)
		}
	}
	if victims != 1 {
		t.Fatal("expected one native deadlock victim", victims)
	}
	t.Log("PASS known MYSQL-1213 retains original connection; refreshed victim is idle and survivor is in_transaction, without replay")
}
