package operation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

func oracleJDBCProductFixture(t *testing.T) (*approvalReviewFixture, string) {
	t.Helper()
	root := os.Getenv("OPSCAIRN_ORACLE_AI_ACCEPTANCE_DIR")
	if root == "" {
		t.Skip("requires dedicated OPSCAIRN_ORACLE_AI_ACCEPTANCE_DIR")
	}
	return jdbcProductFixtureAt(t, root, "/work/dev/jdbc-oracle-ai-", true), root
}

// Only an independent observer/resetter of this owned Oracle fixture.
func oracleJDBCObserve(t *testing.T, statement string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", "--host=unix:///var/run/docker.sock", "exec", "-i", "opscairn-jdbc-oracle-meta-oracle", "sqlplus", "-s", "/", "as", "sysdba")
	command.Stdin = strings.NewReader("WHENEVER SQLERROR EXIT FAILURE\nSET HEADING OFF FEEDBACK OFF PAGESIZE 0\nALTER SESSION SET CONTAINER=FREEPDB1;\n" + statement + ";\nEXIT;\n")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatal("isolated Oracle observation failed", err, string(output))
	}
	return strings.TrimSpace(string(output))
}

func oracleJDBCProductCall(t *testing.T, f *approvalReviewFixture, action string, request operation.ExecutionRequest, emit func(operation.ApprovalView) error) map[string]json.RawMessage {
	t.Helper()
	request.Description = "验证隔离 Oracle JDBC 核心产品路径"
	request.Reason = "仅检查本验收库的原连接、授权、审批和只读边界"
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
		t.Fatal("missing structured Oracle product result")
	}
	return data
}

func TestOracleJDBCProductQueryAndSchema(t *testing.T) {
	f, _ := oracleJDBCProductFixture(t)
	ctx := context.Background()
	oracleJDBCObserve(t, "UPDATE JDBC_USER.AI_ATTEMPTS SET VALUE=0;\nCOMMIT")
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		before := f.reviewer.calls.Load()
		data := oracleJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT OWNER,OBJECT_NAME,OBJECT_TYPE FROM SYS.ALL_OBJECTS WHERE OWNER='JDBC_USER' ORDER BY OBJECT_NAME"}, nil)
		result := mysqlJDBCProductResult(t, data)
		if string(data["isolated"]) != "true" || string(data["read_only"]) != "true" || len(result.Rows) < 4 || result.TransactionState != "rollback_acknowledged" || f.reviewer.calls.Load() != before {
			t.Fatal("independent Oracle catalog query lost original read-only policy")
		}
		business := mysqlJDBCProductResult(t, oracleJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT ID,VALUE FROM AI_COUNTER ORDER BY ID"}, nil))
		if len(business.Rows) != 10 || business.TransactionState != "rollback_acknowledged" || f.reviewer.calls.Load() != before {
			t.Fatal("AS IS business query changed existing query approval or cleanup")
		}
		for _, statement := range []string{"UPDATE AI_COUNTER SET VALUE=99", "SELECT ID FROM AI_COUNTER FOR UPDATE", "SELECT COUNTED_EFFECT(0) FROM SYS.DUAL", "SELECT COUNTED_EFFECT FROM SYS.DUAL", "SELECT * FROM SYS.ALL_TAB_COLUMNS", "SELECT PASSWORD FROM SECRET_PROBE"} {
			outcome, err := f.execute(ctx, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: statement, Description: "验证未覆盖对象拒绝", Reason: "独立只读不能认可自主事务或秘密读取"}, nil)
			if err == nil && !outcome.Failed {
				t.Fatalf("unsupported independent Oracle query executed: %s", statement)
			}
		}
	}
	if oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_ATTEMPTS") != "0" {
		t.Fatal("refused query executed its autonomous function")
	}
	bounded := mysqlJDBCProductResult(t, oracleJDBCProductCall(t, f, "query_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT OWNER,TABLE_NAME,COLUMN_NAME FROM SYS.ALL_TAB_COLUMNS"}, nil))
	if len(bounded.Rows) != dbworkspace.MaxRows || !bounded.Truncated {
		t.Fatal("Oracle query did not retain the shared row budget", len(bounded.Rows), bounded.Truncated)
	}
	audit := auth.NewService(f.db, time.Hour, 4, f.ids)
	access := authz.NewService(f.db, audit, f.ids)
	registry := aitools.New(nil, access, f.databases, operation.NewReadService(access, audit, f.databases), time.Minute)
	arguments, _ := json.Marshal(map[string]string{"database_id": fmt.Sprint(f.database), "kind": "columns", "schema": "JDBC_USER", "table": "META_ITEMS"})
	metadata, err := registry.Execute(ctx, f.actor, aitools.Call{Name: "get_database_schema", Arguments: arguments, SessionToken: f.token})
	var projected dbworkspace.Result
	if err != nil || json.Unmarshal(metadata.Data, &projected) != nil || len(projected.Columns) != 3 || len(projected.Rows) != 2 || strings.Contains(string(metadata.Data), "alpha") {
		t.Fatal("Oracle AI Schema lost its default-free projection", err)
	}
	if _, err := registry.Execute(ctx, f.actor, aitools.Call{Name: "get_database_schema", Arguments: arguments}); err == nil {
		t.Fatal("Oracle AI Schema accepted no original login")
	}
	t.Log("PASS three-mode independent catalog/business query through original SSH/TLS JDBC, direct write/lock/secret refusal, 500-row budget and AI Schema login/three-column projection")
}

func TestOracleJDBCProductASISQuery(t *testing.T) {
	f, _ := oracleJDBCProductFixture(t)
	ctx := context.Background()
	oracleJDBCObserve(t, `CREATE TABLE JDBC_USER.AI_ASIS_ITEMS(ID NUMBER PRIMARY KEY,VALUE NUMBER);
INSERT INTO JDBC_USER.AI_ASIS_ITEMS SELECT LEVEL,0 FROM SYS.DUAL CONNECT BY LEVEL<=600;
CREATE VIEW JDBC_USER.AI_ASIS_VIEW AS SELECT ID,VALUE FROM JDBC_USER.AI_ASIS_ITEMS;
CREATE TABLE JDBC_USER.AI_ASIS_EFFECTS(N NUMBER);
INSERT INTO JDBC_USER.AI_ASIS_EFFECTS VALUES(0);
CREATE FUNCTION JDBC_USER.AI_ASIS_RLS(S VARCHAR2,T VARCHAR2) RETURN VARCHAR2 AUTHID DEFINER AS
 PRAGMA AUTONOMOUS_TRANSACTION;
BEGIN
 UPDATE JDBC_USER.AI_ASIS_EFFECTS SET N=N+1;
 COMMIT;
 RETURN '1=1';
END;
/
COMMIT`)
	t.Cleanup(func() {
		oracleJDBCObserve(t, `DROP VIEW JDBC_USER.AI_ASIS_VIEW;
DROP TABLE JDBC_USER.AI_ASIS_ITEMS PURGE;
DROP FUNCTION JDBC_USER.AI_ASIS_RLS;
DROP TABLE JDBC_USER.AI_ASIS_EFFECTS PURGE`)
	})
	var version idgen.Long
	if err := f.db.QueryRow("SELECT version FROM database_connections WHERE id=$1", f.database).Scan(&version); err != nil {
		t.Fatal(err)
	}
	query := func(statement string) dbworkspace.Result {
		t.Helper()
		result, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, statement)
		if err != nil || result.TransactionState != "rollback_acknowledged" {
			t.Fatal("AS IS query or native read-only cleanup failed", err)
		}
		return result
	}
	if result := query("SELECT ID,VALUE FROM AI_ASIS_VIEW ORDER BY ID"); len(result.Rows) != 500 || !result.Truncated {
		t.Fatal("business view lost bounded results", len(result.Rows))
	}
	if result := query("SELECT a.ID,b.VALUE FROM AI_ASIS_ITEMS a JOIN AI_ASIS_VIEW b ON a.ID=b.ID WHERE a.ID=1"); len(result.Rows) != 1 {
		t.Fatal("business join remained blocked")
	}
	if result := query("SELECT SYS_CONTEXT('USERENV','ISDBA') AS IS_DBA FROM AI_ASIS_ITEMS WHERE ID=1"); mysqlJDBCCell(t, result, 0, 0) != "FALSE" {
		t.Fatal("independent query did not retain the non-SYSDBA identity")
	}
	original, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	revision, _ := original.Snapshot()
	_, revision, _, err = original.Apply(ctx, f.actor, f.token, "begin", "", revision)
	if err != nil {
		t.Fatal(err)
	}
	_, revision, _, err = original.ApplyFullAccessSQL(ctx, f.actor, f.token, "UPDATE AI_ASIS_ITEMS SET VALUE=77 WHERE ID=1", revision)
	if err != nil {
		t.Fatal(err)
	}
	if mysqlJDBCCell(t, query("SELECT VALUE FROM AI_ASIS_ITEMS WHERE ID=1"), 0, 0) != "0" {
		t.Fatal("independent query borrowed original uncommitted data")
	}
	if current, state := original.Snapshot(); current != revision || state != "transaction" {
		t.Fatal("query changed the original transaction")
	}
	_, _, _, err = original.Apply(ctx, f.actor, f.token, "rollback", "", revision)
	if err != nil {
		t.Fatal(err)
	}
	oracleJDBCObserve(t, `BEGIN DBMS_RLS.ADD_POLICY('JDBC_USER','AI_ASIS_ITEMS','AI_ASIS_POLICY','JDBC_USER','AI_ASIS_RLS','SELECT'); END;
/
UPDATE JDBC_USER.AI_ASIS_EFFECTS SET N=0;
COMMIT`)
	if oracleJDBCObserve(t, "SELECT COUNT(*) FROM DBA_POLICIES WHERE OBJECT_OWNER='JDBC_USER' AND OBJECT_NAME='AI_ASIS_ITEMS' AND POLICY_NAME='AI_ASIS_POLICY'") != "1" {
		t.Fatal("dedicated VPD policy was not installed")
	}
	if result := query("SELECT ID,VALUE FROM AI_ASIS_ITEMS WHERE ID=1"); len(result.Rows) != 1 {
		t.Fatal("VPD business SELECT was blocked despite explicit AS IS decision")
	}
	if observed := oracleJDBCObserve(t, "SELECT N FROM JDBC_USER.AI_ASIS_EFFECTS"); observed == "0" {
		t.Fatal("native autonomous side effect was hidden or not exercised")
	}
	t.Log("PASS VPD business SELECT returned normally under outer READ ONLY; its autonomous committed effects survive outer rollback (AS IS risk)")
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "UPDATE AI_ASIS_ITEMS SET VALUE=99"); err == nil {
		t.Fatal("AS IS opened direct query writes")
	}
	if _, err := f.databases.Prepare(ctx, f.actor, f.token, f.database, "SELECT ID FROM AI_ASIS_ITEMS", true); err == nil {
		t.Fatal("AI browse permission became human execute permission")
	}
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, "", f.database, version, "SELECT ID FROM AI_ASIS_ITEMS"); err == nil {
		t.Fatal("query accepted missing login")
	}
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version+1, "SELECT ID FROM AI_ASIS_ITEMS"); err == nil {
		t.Fatal("query accepted a stale resource version")
	}
	oracleJDBCObserve(t, "UPDATE JDBC_USER.AI_ATTEMPTS SET VALUE=0;\nCOMMIT")
	limited, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	result, err := f.databases.QueryReadOnly(limited, f.actor, f.token, f.database, version, "SELECT COUNTED_EFFECT(8) AS EFFECT FROM AI_ASIS_VIEW WHERE ID=1")
	cancel()
	if err == nil || len(result.Rows) != 0 || oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_ATTEMPTS") != "1" {
		t.Fatal("cancelled autonomous query exposed rows or replayed effects", err)
	}
	audit := auth.NewService(f.db, time.Hour, 4, f.ids)
	access := authz.NewService(f.db, audit, f.ids)
	if err := access.SetDatabaseGrants(ctx, f.admin, f.database, []authz.DatabaseGrant{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "SELECT ID FROM AI_ASIS_ITEMS"); err == nil {
		t.Fatal("revoked business query remained authorized")
	}
	t.Log("PASS bounded business view/join, non-SYSDBA query, separate pending state, direct write denial, original ACL/version/login and cancel without replay")
}

func TestOracleJDBCProductOriginalAISessionAndApproval(t *testing.T) {
	f, _ := oracleJDBCProductFixture(t)
	ctx := context.Background()
	oracleJDBCObserve(t, "UPDATE JDBC_USER.AI_COUNTER SET VALUE=0;\nCOMMIT")
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	opened := oracleJDBCProductCall(t, f, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database}, nil)
	var view operation.ExecutionSessionView
	if json.Unmarshal(opened["session"], &view) != nil || view.ID == 0 {
		t.Fatal("Oracle AI session not opened")
	}
	call := func(action, statement string, emit func(operation.ApprovalView) error) map[string]json.RawMessage {
		t.Helper()
		return oracleJDBCProductCall(t, f, action, operation.ExecutionRequest{SessionID: view.ID, SQL: statement}, emit)
	}
	execute := func(statement string) dbworkspace.Result {
		t.Helper()
		return mysqlJDBCProductResult(t, call("execute_sql", statement, nil))
	}
	before := f.reviewer.calls.Load()
	identity := mysqlJDBCCell(t, execute("SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL"), 0, 0)
	if result := execute("UPDATE AI_COUNTER SET VALUE=1 WHERE ID=1"); result.Affected != 1 || result.UpdatedRows != "1" || oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_COUNTER WHERE ID=1") != "1" {
		t.Fatal("Oracle Full lost native autocommit/count")
	}
	call("begin_transaction", "", nil)
	execute("UPDATE AI_COUNTER SET VALUE=2 WHERE ID=1")
	if oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_COUNTER WHERE ID=1") != "1" || mysqlJDBCCell(t, execute("SELECT VALUE FROM AI_COUNTER WHERE ID=1"), 0, 0) != "2" {
		t.Fatal("Oracle original uncommitted connection was replaced")
	}
	call("rollback_transaction", "", nil)
	if mysqlJDBCCell(t, execute("SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL"), 0, 0) != identity {
		t.Fatal("Oracle session changed after rollback")
	}
	call("begin_transaction", "", nil)
	execute("UPDATE AI_COUNTER SET VALUE=2 WHERE ID=1")
	committed := call("commit_transaction", "", nil)
	if string(committed["transaction_state"]) != `"commit_acknowledged"` || oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_COUNTER WHERE ID=1") != "2" {
		t.Fatal("Oracle explicit commit was not acknowledged or visible")
	}
	call("begin_transaction", "", nil)
	execute("UPDATE AI_COUNTER SET VALUE=3 WHERE ID=1")
	execute("CREATE TABLE JDBC_AI_DDL(ID NUMBER)")
	execute("UPDATE AI_COUNTER SET VALUE=4 WHERE ID=1")
	call("rollback_transaction", "", nil)
	if oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_COUNTER WHERE ID=1") != "3" {
		t.Fatal("Oracle DDL implicit commit was hidden")
	}
	call("begin_transaction", "", nil)
	execute("UPDATE AI_COUNTER SET VALUE=5 WHERE ID=1")
	outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: view.ID, SQL: "CREATE TABLE JDBC_AI_DDL(ID NUMBER)", Description: "验证失败DDL", Reason: "原生失败DDL也可能提交前序写入"}, nil)
	if err == nil && !outcome.Failed || !strings.Contains(string(outcome.Data), "ORA-00955") {
		t.Fatal("Oracle original DDL diagnostic missing", err, string(outcome.Data))
	}
	execute("UPDATE AI_COUNTER SET VALUE=6 WHERE ID=1")
	call("rollback_transaction", "", nil)
	if oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_COUNTER WHERE ID=1") != "5" || mysqlJDBCCell(t, execute("SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL"), 0, 0) != identity || f.reviewer.calls.Load() != before {
		t.Fatal("failed Oracle DDL lost native commit/continuation/Full policy")
	}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		approved, advice := false, false
		before := f.reviewer.calls.Load()
		result := mysqlJDBCProductResult(t, call("execute_sql", "UPDATE AI_COUNTER SET VALUE=VALUE+1 WHERE ID=2", func(view operation.ApprovalView) error {
			if !view.Mandatory || view.Risk != "unknown" {
				return fmt.Errorf("unproved Oracle effects acquired automatic approval")
			}
			if view.Review != nil {
				advice = view.Review.Purpose == "advice"
			}
			approved = approved || view.Decision == "pending" && view.ReviewStatus != "reviewing"
			return f.approve(ctx, view)
		}))
		if result.Affected != 1 || !approved || mode == operation.ApproveForMe && (!advice || f.reviewer.calls.Load() != before+1) || mode == operation.RequestApproval && f.reviewer.calls.Load() != before {
			t.Fatal("Oracle Request/Help lost actual count or final human decision")
		}
		if len(execute("SELECT ID,VALUE FROM AI_COUNTER WHERE ID=2").Rows) != 1 {
			t.Fatal("explicitly approved Oracle original table read failed")
		}
	}
	call("close_execution_session", "", nil)
	t.Log("PASS original Oracle SID/autocommit/UPDATE count, explicit transactions, successful/failed DDL implicit commits and native-error continuation; Full no Reviewer, Request/Help final human approval and advice")
}

func TestOracleJDBCOriginalBindingAndFailureCleanup(t *testing.T) {
	f, root := oracleJDBCProductFixture(t)
	ctx := context.Background()
	oracleJDBCObserve(t, "UPDATE JDBC_USER.AI_ATTEMPTS SET VALUE=0;\nCOMMIT")
	session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	revision, _ := session.Snapshot()
	facts, err := session.InspectSQL(ctx, f.actor, f.token, "UPDATE AI_COUNTER SET VALUE=7 WHERE ID=3")
	if err != nil || facts.Automatic || facts.Fingerprint == "" {
		t.Fatal("Oracle inspection forged automatic capability", err)
	}
	if _, _, _, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", "UPDATE AI_COUNTER SET VALUE=8 WHERE ID=3", revision, facts.Fingerprint); err == nil {
		t.Fatal("Oracle approved SQL could be replaced")
	}
	_, revision, _, err = session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", "UPDATE AI_COUNTER SET VALUE=7 WHERE ID=3", revision, facts.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := session.ApplyWithSQLFacts(ctx, f.actor, f.token, "execute", "UPDATE AI_COUNTER SET VALUE=7 WHERE ID=3", revision, facts.Fingerprint); err == nil {
		t.Fatal("old Oracle facts were reused after dispatch")
	}
	observed, err := f.databases.GetExecutionSessionContext(ctx, f.actor, f.token, session.ID)
	current, _ := session.Snapshot()
	if err != nil || current != revision || observed.TransactionState != "unknown" || observed.ReadOnly != nil || observed.IsolationLevel != "" {
		t.Fatal("Oracle context fabricated native facts or changed revision", err)
	}
	other, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	limited, cancel := context.WithCancel(ctx)
	type terminal struct {
		state string
		err   error
	}
	done := make(chan terminal, 1)
	go func() {
		_, _, state, err := session.ApplyFullAccessSQL(limited, f.actor, f.token, "SELECT COUNTED_EFFECT(20) FROM SYS.DUAL", revision)
		done <- terminal{state, err}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_ATTEMPTS") != "1" {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("Oracle write-bearing function did not enter execution")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case result := <-done:
		if result.err == nil || result.state != "lost" {
			t.Fatal("cancelled Oracle handle remained reusable", result.state, result.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Oracle cancellation did not return")
	}
	if _, _, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT COUNTED_EFFECT(0) FROM SYS.DUAL", revision); err == nil || oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_ATTEMPTS") != "1" {
		t.Fatal("lost Oracle handle replayed a side effect")
	}
	otherRevision, _ := other.Snapshot()
	if result, _, _, err := other.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT 88 FROM SYS.DUAL", otherRevision); err != nil || mysqlJDBCCell(t, result, 0, 0) != "88" {
		t.Fatal("Oracle cancellation affected another original session", err)
	}
	session.Close()
	mysqlJDBCKillOwnedWorker(t, root)
	deadline = time.Now().Add(5 * time.Second)
	for {
		_, state := other.Snapshot()
		if state == "lost" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("shared worker loss did not invalidate original Oracle connection")
		}
		time.Sleep(20 * time.Millisecond)
	}
	other.Close()
	fresh, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	revision, _ = fresh.Snapshot()
	if result, _, _, err := fresh.ApplyFullAccessSQL(ctx, f.actor, f.token, "SELECT 77 FROM SYS.DUAL", revision); err != nil || mysqlJDBCCell(t, result, 0, 0) != "77" {
		t.Fatal("explicit fresh Oracle Open failed", err)
	}
	t.Log("PASS original Oracle SQL/revision binding and unknown context; in-flight cancellation with autonomous effect exactly once, another session survives, worker loss invalidates old handle and explicit new Open succeeds")
}

func TestOracleJDBCProductCurrentAuthorization(t *testing.T) {
	f, _ := oracleJDBCProductFixture(t)
	ctx := context.Background()
	var version idgen.Long
	if err := f.db.QueryRow("SELECT version FROM database_connections WHERE id=$1", f.database).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if session, err := f.databases.OpenExecutionSessionAtVersion(ctx, f.actor, f.token, f.database, version+1); err == nil {
		session.Close()
		t.Fatal("Oracle opened a different sealed target version")
	}
	if session, err := f.databases.OpenExecutionSession(ctx, f.actor, "", f.database); err == nil {
		session.Close()
		t.Fatal("Oracle AI Open accepted no original login")
	}
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, "", f.database, version, "SELECT 1 FROM SYS.DUAL"); err == nil {
		t.Fatal("Oracle query accepted no original login")
	}
	baseline := oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_COUNTER WHERE ID=4")
	open := func() *dbworkspace.ExecutionSession {
		t.Helper()
		session, err := f.databases.OpenExecutionSession(ctx, f.actor, f.token, f.database)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(session.Close)
		return session
	}
	refused := func(session *dbworkspace.ExecutionSession) {
		t.Helper()
		revision, _ := session.Snapshot()
		if _, _, _, err := session.ApplyFullAccessSQL(ctx, f.actor, f.token, "UPDATE AI_COUNTER SET VALUE=VALUE+1 WHERE ID=4", revision); err == nil {
			t.Fatal("Oracle dispatched after its original authority changed")
		}
		if _, state := session.Snapshot(); state != "lost" {
			t.Fatal("Oracle invalid authority retained a usable handle", state)
		}
	}
	session := open()
	if _, err := f.db.Exec("DELETE FROM database_grants WHERE user_id=$1 AND connection_id=$2", f.actor.ID, f.database); err != nil {
		t.Fatal(err)
	}
	refused(session)
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "SELECT 1 FROM SYS.DUAL"); err == nil {
		t.Fatal("Oracle independent query ignored current resource revocation")
	}
	if _, err := f.db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,true)", f.actor.ID, f.database); err != nil {
		t.Fatal(err)
	}
	session = open()
	if _, err := f.db.Exec("UPDATE database_connections SET version=version+1 WHERE id=$1", f.database); err != nil {
		t.Fatal(err)
	}
	refused(session)
	if _, err := f.databases.QueryReadOnly(ctx, f.actor, f.token, f.database, version, "SELECT 1 FROM SYS.DUAL"); err == nil {
		t.Fatal("Oracle independent query changed its sealed version")
	}
	session = open()
	if _, err := f.db.Exec("UPDATE sessions SET revoked_at=now() WHERE user_id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	refused(session)
	if oracleJDBCObserve(t, "SELECT VALUE FROM JDBC_USER.AI_COUNTER WHERE ID=4") != baseline {
		t.Fatal("refused Oracle execution changed the database")
	}
	t.Log("PASS original login and sealed-version admission; current ACL, target revision and login revocation invalidate the original handle without dispatching UPDATE")
}
