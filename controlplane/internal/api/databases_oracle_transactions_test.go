package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Reusable public API contract for a future Oracle JDBC path. The native
// Oracle driver is retired, so the current native test suite does not call it.
func exerciseOracleManagedWorkspace(t *testing.T, request func(string, string, string, any, int) []byte, admin, token, base string, user idgen.ID, platform *sql.DB) {
	t.Helper()
	name := fmt.Sprintf("otx_%d", time.Now().UnixNano())
	run := func(statement string, transaction idgen.ID, needsConfirmation bool, want string) *dbworkspace.Result {
		t.Helper()
		t.Log("Oracle manual probe:", statement)
		prepared := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"sql": statement, "transaction_id": transaction}, 201))
		if prepared.RequiresConfirmation != needsConfirmation {
			t.Fatalf("Oracle SQL confirmation: got %t, want %t", prepared.RequiresConfirmation, needsConfirmation)
		}
		request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", prepared.ID), map[string]string{"digest": prepared.Digest}, 202)
		finished := waitNativeAPIExecution(t, request, token, prepared)
		if finished.Status != want || finished.Result == nil {
			t.Fatal("Oracle manual SQL status mismatch", finished.Status)
		}
		if transaction != 0 && want == "succeeded" && finished.Result.Message != "语句已执行。" {
			t.Fatal("Oracle persisted execution incorrectly claimed its effects were uncommitted")
		}
		return finished.Result
	}
	status := func(item dbworkspace.Transaction) dbworkspace.Transaction {
		t.Helper()
		var current dbworkspace.Transaction
		if json.Unmarshal(request(token, "GET", fmt.Sprintf("/api/database-transactions/%d", item.ID), nil, 200), &current) != nil {
			t.Fatal("Oracle session status unavailable")
		}
		return current
	}
	begin := func() dbworkspace.Transaction {
		t.Helper()
		var item dbworkspace.Transaction
		if json.Unmarshal(request(token, "POST", base+"/transactions", nil, 201), &item) != nil || item.ID == 0 || item.AffectedKnown || item.SQLSequence != "0" || item.NativeState != "unknown" {
			t.Fatal("Oracle manual client mode unavailable")
		}
		return item
	}
	end := func(item dbworkspace.Transaction, commit bool) {
		t.Helper()
		action := "rollback"
		if commit {
			action = "commit"
		}
		var ended dbworkspace.Transaction
		current := status(item)
		request(token, "POST", fmt.Sprintf("/api/database-transactions/%d/%s", item.ID, action), map[string]any{"confirmed": false, "revision": current.Revision}, 400)
		if json.Unmarshal(request(token, "POST", fmt.Sprintf("/api/database-transactions/%d/%s", item.ID, action), map[string]any{"confirmed": true, "revision": current.Revision}, 200), &ended) != nil || ended.Outcome != action+"_acknowledged" || ended.AffectedKnown || ended.SQLSequence != "0" {
			t.Fatal("Oracle end overstated or lost its native acknowledgement")
		}
		var recorded int
		if err := platform.QueryRow("SELECT count(*) FROM audit_logs WHERE action=$1 AND target=$2 AND detail->>'transaction_outcome'=$3", "database.transaction."+ended.State, fmt.Sprint(item.ID), ended.Outcome).Scan(&recorded); err != nil || recorded != 1 {
			t.Fatal("Oracle transaction acknowledgement missing durable audit")
		}
	}
	value := func(transaction idgen.ID, want string) {
		t.Helper()
		result := run("SELECT value FROM "+name+" WHERE id=1", transaction, true, "succeeded")
		if len(result.Rows) != 1 || result.Rows[0][0] == nil || *result.Rows[0][0] != want {
			t.Fatal("Oracle original transaction isolation/persistence mismatch")
		}
	}
	for _, action := range []string{"COMMIT WORK", "ROLLBACK WORK"} {
		prepared := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"sql": action}, 201))
		if prepared.RequiresConfirmation {
			t.Fatal("empty Oracle lifecycle command added a second SQL confirmation")
		}
		request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", prepared.ID), map[string]string{"digest": prepared.Digest}, 202)
		finished := waitNativeAPIExecution(t, request, token, prepared)
		want := "commit_acknowledged"
		if action == "ROLLBACK WORK" {
			want = "rollback_acknowledged"
		}
		if finished.Status != "succeeded" || finished.Result == nil || finished.Result.TransactionState != want {
			t.Fatal("empty Oracle end lost its native acknowledgement")
		}
	}
	var plan dbworkspace.SQLPlan
	if json.Unmarshal(request(token, "POST", base+"/sql-plan", map[string]any{"sql": "SELECT 1 FROM SYS.DUAL; COMMIT WORK; SELECT 2 FROM SYS.DUAL;"}, 200), &plan) != nil || !plan.HasControls || len(plan.Steps) != 3 || plan.Steps[1].Kind != "commit" {
		t.Fatal("Oracle SQL lifecycle plan lost exact order")
	}
	for _, statement := range []string{"SELECT 1 FROM SYS.DUAL; COMMIT", "COMMIT WRITE NOWAIT", "ROLLBACK TO SAVEPOINT sp1"} {
		request(token, "POST", base+"/executions", map[string]any{"sql": statement}, 400)
	}
	run("CREATE TABLE "+name+" (id NUMBER PRIMARY KEY,value VARCHAR2(50)); INSERT INTO "+name+" VALUES(1,'initial')", 0, true, "succeeded")
	var manual dbworkspace.Transaction
	revoked := false
	defer func() {
		if revoked {
			request(admin, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: user, Access: authz.DatabaseReadWrite}}}, 204)
		}
		if manual.ID != 0 && status(manual).State == "active" {
			end(manual, false)
		}
		run("DROP TABLE "+name+" PURGE", 0, true, "succeeded")
	}()
	manual = begin()
	request(admin, "GET", fmt.Sprintf("/api/database-transactions/%d", manual.ID), nil, 404)
	request(token, "POST", base+"/executions", map[string]any{"sql": "COMMIT", "transaction_id": manual.ID}, 400)
	identitySQL := "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL"
	pinned := run(identitySQL, manual.ID, true, "succeeded")
	if len(pinned.Rows) != 1 || pinned.Rows[0][0] == nil {
		t.Fatal("Oracle original session identity missing")
	}
	identity := *pinned.Rows[0][0]
	run("UPDATE "+name+" SET value='pending' WHERE id=1", manual.ID, false, "succeeded")
	value(0, "initial")
	value(manual.ID, "pending")
	failed := run("SELECT missing_column FROM "+name, manual.ID, true, "unknown")
	if failed.ErrorCode != "ORA-00904" || status(manual).State != "active" {
		t.Fatal("Oracle statement failure incorrectly aborted the session")
	}
	after := run(identitySQL, manual.ID, true, "succeeded")
	if len(after.Rows) != 1 || after.Rows[0][0] == nil || *after.Rows[0][0] != identity {
		t.Fatal("Oracle SQL error replaced the original session")
	}
	request(token, "POST", fmt.Sprintf("/api/database-transactions/%d/commit", manual.ID), map[string]any{"confirmed": true, "revision": manual.Revision}, 409)
	end(manual, true)
	value(0, "pending")
	manual = begin()
	run("UPDATE "+name+" SET value='ddl_commit' WHERE id=1", manual.ID, false, "succeeded")
	run("ALTER TABLE "+name+" ADD note VARCHAR2(10)", manual.ID, true, "succeeded")
	if status(manual).SQLSequence != "0" {
		t.Fatal("Oracle DDL did not reset the client segment")
	}
	value(0, "ddl_commit")
	run("UPDATE "+name+" SET value='after_ddl_pending' WHERE id=1", manual.ID, false, "succeeded")
	value(0, "ddl_commit")
	end(manual, false)
	value(0, "ddl_commit")
	manual = begin()
	run("UPDATE "+name+" SET value='failed_ddl_commit' WHERE id=1", manual.ID, false, "succeeded")
	failed = run("CREATE TABLE "+name+" (id NUMBER)", manual.ID, true, "unknown")
	if failed.ErrorCode != "ORA-00955" || status(manual).SQLSequence != "0" {
		t.Fatal("Oracle failed DDL lost its segment boundary")
	}
	end(manual, false)
	value(0, "failed_ddl_commit")
	manual = begin()
	run("UPDATE "+name+" SET value='revoked_pending' WHERE id=1", manual.ID, false, "succeeded")
	revoked = true
	request(admin, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{}}, 204)
	request(token, "GET", fmt.Sprintf("/api/database-transactions/%d", manual.ID), nil, 403)
	deadline := time.Now().Add(4 * time.Second)
	closed := false
	for time.Now().Before(deadline) {
		var count int
		if err := platform.QueryRow("SELECT count(*) FROM audit_logs WHERE action='database.transaction.expired' AND target=$1", fmt.Sprint(manual.ID)).Scan(&count); err != nil {
			t.Fatal("Oracle revoked-session audit unavailable")
		}
		if count == 1 {
			closed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	request(admin, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: user, Access: authz.DatabaseReadWrite}}}, 204)
	revoked = false
	if ended := status(manual); !closed || ended.State != "expired" || ended.Outcome != "rollback_acknowledged" || ended.AffectedKnown {
		t.Fatal("Oracle revoked live session did not close conservatively")
	}
	value(0, "failed_ddl_commit")
	t.Log("Oracle manual API passed original session/error continuation, confirmation/revision, isolation, DDL implicit commit and post-DDL rollback")
}
