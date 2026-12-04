package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Opt-in native API tests operate only against this round's dedicated CT161
// loopback instances. The platform uses the separate disposable PG cluster.
func exerciseNativeDatabaseWorkspace(t *testing.T, request func(string, string, string, any, int) []byte, admin, token string, user idgen.ID, platform *sql.DB, readOnly func(idgen.ID, idgen.Long, string) (dbworkspace.Result, error)) {
	t.Helper()
	if os.Getenv("OPSCAIRN_NATIVE_DATABASE_CT161") != "1" {
		return
	}
	for _, target := range []struct {
		engine, file string
		port         int
	}{
		{"mariadb", "/var/lib/opscairn-multidb-test/test-private.json", 3307},
		{"mysql", "/var/lib/opscairn-mysql-test/test-private.json", 3308},
		{"mysql", "/var/lib/opscairn-mysql57-test/test-private.json", 3309},
	} {
		encoded, err := os.ReadFile(target.file)
		if err != nil {
			t.Fatal("designated native API credentials unavailable")
		}
		var secret struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Database string `json:"database"`
		}
		err = json.Unmarshal(encoded, &secret)
		clear(encoded)
		if err != nil || secret.Username != "opscairn_test" || secret.Database != "opscairn_acceptance" {
			t.Fatal("native API credentials are not the designated test target")
		}
		input := dbworkspace.Input{Name: "native API " + target.engine, Engine: target.engine, Address: "127.0.0.1", Port: target.port, Database: secret.Database, Username: secret.Username, TLSMode: "require", Password: &secret.Password}
		var saved struct {
			ID      idgen.ID   `json:"id"`
			Version idgen.Long `json:"version"`
		}
		response := request(admin, "POST", "/api/databases", input, 200)
		if bytes.Contains(response, []byte(secret.Password)) {
			t.Fatal("native credential leaked")
		}
		if json.Unmarshal(response, &saved) != nil || saved.ID == 0 {
			t.Fatal("native connection missing identity")
		}
		if err := platform.QueryRow("SELECT version FROM database_connections WHERE id=$1", saved.ID).Scan(&saved.Version); err != nil {
			t.Fatal("native query connection version unavailable")
		}
		base := fmt.Sprintf("/api/databases/%d", saved.ID)
		request(admin, "POST", base+"/test", nil, 200)
		request(token, "GET", base+"/metadata", nil, 403)
		grant := func(level authz.DatabaseAccess) {
			request(admin, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: user, Access: level}}}, 204)
		}
		grant(authz.DatabaseReadOnly)
		request(token, "GET", base+"/metadata?kind=schemas", nil, 200)
		request(token, "GET", base+"/metadata?kind=tables", nil, 200)
		{
			var metadata struct {
				ServerVersion string `json:"server_version"`
			}
			if json.Unmarshal(request(token, "GET", base+"/metadata?kind=columns&schema=opscairn_acceptance&table=transactional_test", nil, 200), &metadata) != nil || metadata.ServerVersion == "" || target.port == 3309 && metadata.ServerVersion != "5.7.44" {
				t.Fatal("native metadata missing actual server version", target.port)
			}
			t.Log("actual native server:", target.engine, target.port, metadata.ServerVersion)
			result, err := readOnly(saved.ID, saved.Version, "SELECT COUNT(*) FROM transactional_test")
			if err != nil || len(result.Rows) != 1 || result.ServerVersion != metadata.ServerVersion || result.TransactionState != "rollback_acknowledged" {
				t.Fatal("native independent query did not use visible-only authorization and locked facts", err)
			}
			if _, err := readOnly(saved.ID, saved.Version+1, "SELECT COUNT(*) FROM transactional_test"); !errors.Is(err, dbworkspace.ErrConflict) {
				t.Fatal("native independent query ignored its sealed connection version")
			}
			if result, err := readOnly(saved.ID, saved.Version, "SELECT * FROM write_view"); !errors.Is(err, dbworkspace.ErrQueryCapability) || len(result.Rows) != 0 {
				t.Fatal("native query executed an unchecked definer view")
			}
			request(admin, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{}}, 204)
			if _, err := readOnly(saved.ID, saved.Version, "SELECT 1"); err == nil {
				t.Fatal("native independent query survived resource revocation")
			}
			grant(authz.DatabaseReadOnly)
		}
		query := "SELECT NULL AS n, '中文' AS text, 9223372036854775807 AS big"
		request(token, "POST", base+"/executions", map[string]any{"sql": "UPDATE transactional_test SET value=1"}, 400)
		grant(authz.DatabaseReadWrite)
		prepare := func(sql string) dbworkspace.Execution {
			return decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"sql": sql}, 201))
		}
		confirmPath := func(e dbworkspace.Execution) string {
			return fmt.Sprintf("/api/database-executions/%d/confirm", e.ID)
		}
		prepared := prepare(query)
		if prepared.RequiresConfirmation {
			t.Fatal("native read confirmation policy mismatch", target.engine)
		}
		request(token, "POST", confirmPath(prepared), map[string]string{"digest": prepared.Digest}, 202)
		var finished dbworkspace.Execution
		deadline := time.Now().Add(35 * time.Second)
		for time.Now().Before(deadline) {
			finished = decodeDatabaseExecution(t, request(token, "GET", fmt.Sprintf("/api/database-executions/%d", prepared.ID), nil, 200))
			if finished.Status != "running" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if finished.Result == nil {
			t.Fatal("native API returned no execution result", target.engine, finished.Status)
		}
		rows := finished.Result.Rows
		if finished.Status != "succeeded" || len(rows) != 1 || len(rows[0]) != 3 || rows[0][0] != nil || rows[0][1] == nil || *rows[0][1] != "中文" || rows[0][2] == nil || *rows[0][2] != "9223372036854775807" {
			t.Fatal("native API result mismatch", target.engine, finished.Status)
		}
		request(token, "POST", confirmPath(prepared), map[string]string{"digest": prepared.Digest}, 409)
		exerciseMySQLManagedWorkspace(t, request, admin, token, base, platform)
		prepared = prepare(query)
		grant(authz.DatabaseReadOnly)
		request(token, "POST", confirmPath(prepared), map[string]string{"digest": prepared.Digest}, 403)
		request(admin, "DELETE", base, nil, 204)
		t.Log("native API admission, query and revocation passed:", target.engine)
	}
}

func waitNativeAPIExecution(t *testing.T, request func(string, string, string, any, int) []byte, token string, prepared dbworkspace.Execution) dbworkspace.Execution {
	t.Helper()
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		finished := decodeDatabaseExecution(t, request(token, "GET", fmt.Sprintf("/api/database-executions/%d", prepared.ID), nil, 200))
		if finished.Status != "running" {
			return finished
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("native API execution did not finish")
	return dbworkspace.Execution{}
}

func exerciseMySQLManagedWorkspace(t *testing.T, request func(string, string, string, any, int) []byte, admin, token, base string, platform *sql.DB) {
	t.Helper()
	name := fmt.Sprintf("api_native_tx_%d", time.Now().UnixNano())
	run := func(sql string, transaction idgen.ID, confirmed bool, want string) dbworkspace.Execution {
		t.Helper()
		prepared := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"sql": sql, "transaction_id": transaction}, 201))
		if prepared.RequiresConfirmation != confirmed {
			t.Fatal("native manual SQL confirmation mismatch")
		}
		request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", prepared.ID), map[string]string{"digest": prepared.Digest}, 202)
		finished := waitNativeAPIExecution(t, request, token, prepared)
		if finished.Status != want || finished.Result == nil {
			t.Fatal("native manual execution status mismatch", finished.Status)
		}
		return finished
	}
	for _, action := range []string{"commit", "rollback"} {
		finished := run(strings.ToUpper(action), 0, false, "succeeded")
		if finished.Result.TransactionState != action+"_acknowledged" {
			t.Fatal("empty native end did not retain its acknowledged outcome")
		}
	}
	for _, statement := range []string{"BEGIN; SELECT 1", "COMMIT AND CHAIN", "ROLLBACK RELEASE", "SET autocommit=1"} {
		request(token, "POST", base+"/executions", map[string]any{"sql": statement}, 400)
	}
	run("CREATE TABLE "+name+" (id INT PRIMARY KEY,value VARCHAR(50)) ENGINE=InnoDB; INSERT INTO "+name+" VALUES(1,'initial'); CREATE TABLE "+name+"_myisam (id INT PRIMARY KEY,value VARCHAR(50)) ENGINE=MyISAM; INSERT INTO "+name+"_myisam VALUES(1,'initial')", 0, true, "succeeded")
	var cleanupManual func()
	defer func() {
		if cleanupManual != nil {
			cleanupManual()
		}
		run("DROP TABLE "+name+", "+name+"_myisam", 0, true, "succeeded")
	}()
	readOutside := func(table, want string) {
		t.Helper()
		finished := run("SELECT value FROM "+table+" WHERE id=1", 0, false, "succeeded")
		rows := finished.Result.Rows
		if len(rows) != 1 || rows[0][0] == nil || *rows[0][0] != want {
			t.Fatal("native manual transaction persistence mismatch")
		}
	}
	begin := func() dbworkspace.Transaction {
		t.Helper()
		var item dbworkspace.Transaction
		if json.Unmarshal(request(token, "POST", base+"/transactions", nil, 201), &item) != nil || item.ID == 0 || item.NativeState != "unknown" || item.AffectedKnown || item.SQLSequence != "0" {
			t.Fatal("native manual session did not preserve unknown native state and conservative effects")
		}
		return item
	}
	status := func(item dbworkspace.Transaction) dbworkspace.Transaction {
		t.Helper()
		var current dbworkspace.Transaction
		if json.Unmarshal(request(token, "GET", fmt.Sprintf("/api/database-transactions/%d", item.ID), nil, 200), &current) != nil {
			t.Fatal("native manual status decode failed")
		}
		return current
	}
	end := func(item dbworkspace.Transaction, commit bool) {
		t.Helper()
		current := status(item)
		action, outcome := "rollback", "rollback_acknowledged"
		if commit {
			action, outcome = "commit", "commit_acknowledged"
		}
		var ended dbworkspace.Transaction
		path := fmt.Sprintf("/api/database-transactions/%d/%s", item.ID, action)
		if json.Unmarshal(request(token, "POST", path, map[string]any{"confirmed": true, "revision": current.Revision}, 200), &ended) != nil || ended.Outcome != outcome || ended.NativeState != "unknown" || ended.AffectedKnown || ended.SQLSequence != "0" {
			t.Fatal("native end lost acknowledged boundary or overstated reversible effects")
		}
		var recorded int
		if err := platform.QueryRow("SELECT count(*) FROM audit_logs WHERE action=$1 AND target=$2 AND detail->>'transaction_outcome'=$3", "database.transaction."+ended.State, fmt.Sprint(item.ID), outcome).Scan(&recorded); err != nil || recorded != 1 {
			t.Fatal("native transaction outcome was not durably audited")
		}
	}
	manual := begin()
	cleanupManual = func() {
		current := status(manual)
		if current.State == "active" || current.State == "failed" {
			end(manual, false)
		}
	}
	path := fmt.Sprintf("/api/database-transactions/%d", manual.ID)
	request(admin, "GET", path, nil, 404)
	pinned := run("SELECT CONNECTION_ID()", manual.ID, false, "succeeded")
	if len(pinned.Result.Rows) != 1 || pinned.Result.Rows[0][0] == nil {
		t.Fatal("manual physical connection identity unavailable")
	}
	physicalID := *pinned.Result.Rows[0][0]
	if status(manual).SQLSequence != "1" {
		t.Fatal("first ordinary SQL did not increment the client count")
	}
	starts := run("SHOW SESSION STATUS LIKE 'Com_begin'", manual.ID, false, "succeeded")
	if len(starts.Result.Rows) != 1 || len(starts.Result.Rows[0]) != 2 || starts.Result.Rows[0][1] == nil || *starts.Result.Rows[0][1] != "0" {
		t.Fatal("manual autocommit=0 mode injected an unnecessary BEGIN")
	}
	run("UPDATE "+name+" SET value='pending' WHERE id=1", manual.ID, false, "succeeded")
	inside := run("SELECT value FROM "+name+" WHERE id=1", manual.ID, false, "succeeded")
	if len(inside.Result.Rows) != 1 || inside.Result.Rows[0][0] == nil || *inside.Result.Rows[0][0] != "pending" {
		t.Fatal("ordinary manual read did not keep its original RW session")
	}
	readOutside(name, "initial")
	request(token, "POST", path+"/commit", map[string]any{"confirmed": false, "revision": status(manual).Revision}, 400)
	request(token, "POST", path+"/commit", map[string]any{"confirmed": true, "revision": manual.Revision}, 409)
	failed := run("UPDATE "+name+" SET missing_column=1", manual.ID, true, "unknown")
	if failed.Result.ErrorCode != "MYSQL-1054" || status(manual).NativeState != "unknown" || status(manual).State != "active" {
		t.Fatal("ordinary native SQL error incorrectly aborted the whole transaction")
	}
	if status(manual).SQLSequence != "4" {
		t.Fatal("confirmed SQL failure changed the completed statement count")
	}
	afterError := run("SELECT CONNECTION_ID()", manual.ID, false, "succeeded")
	if len(afterError.Result.Rows) != 1 || afterError.Result.Rows[0][0] == nil || *afterError.Result.Rows[0][0] != physicalID {
		t.Fatal("native error replaced the pinned physical connection")
	}
	end(manual, true)
	readOutside(name, "pending")
	manual = begin()
	run("BEGIN", manual.ID, true, "succeeded")
	starts = run("SHOW SESSION STATUS LIKE 'Com_begin'", manual.ID, false, "succeeded")
	if len(starts.Result.Rows) != 1 || starts.Result.Rows[0][1] == nil || *starts.Result.Rows[0][1] != "1" {
		t.Fatal("explicit first BEGIN was preceded by an extra automatic BEGIN")
	}
	end(manual, false)
	manual = begin()
	secondPin := run("SELECT CONNECTION_ID()", manual.ID, false, "succeeded")
	if len(secondPin.Result.Rows) != 1 || secondPin.Result.Rows[0][0] == nil {
		t.Fatal("second native session identity unavailable")
	}
	physicalID = *secondPin.Result.Rows[0][0]
	run("UPDATE "+name+" SET value='repeat_begin' WHERE id=1", manual.ID, false, "succeeded")
	run("BEGIN", manual.ID, true, "succeeded")
	repeated := run("SELECT CONNECTION_ID()", manual.ID, false, "succeeded")
	if len(repeated.Result.Rows) != 1 || repeated.Result.Rows[0][0] == nil || *repeated.Result.Rows[0][0] != physicalID {
		t.Fatal("repeated BEGIN lost its original physical connection")
	}
	readOutside(name, "repeat_begin")
	run("UPDATE "+name+" SET value='ddl_failed_commit' WHERE id=1", manual.ID, false, "succeeded")
	ddlFailure := run("CREATE TABLE "+name+" (id INT)", manual.ID, true, "unknown")
	if ddlFailure.Result.ErrorCode != "MYSQL-1050" || status(manual).SQLSequence != "0" {
		t.Fatal("dispatched failed DDL did not start a new client count segment")
	}
	readOutside(name, "ddl_failed_commit")
	batchFailure := run("SELECT 1; /* CREATE TABLE ignored */ SELECT 2; SELECT missing_column; SELECT 4", manual.ID, false, "unknown")
	if batchFailure.Result.StatementCount != 3 || status(manual).SQLSequence != "2" {
		t.Fatal("partial batch counted an error or an undispatched statement")
	}
	request(token, "POST", base+"/executions", map[string]any{"sql": "CREATE TABLE invalid (", "transaction_id": manual.ID}, 400)
	if status(manual).SQLSequence != "2" {
		t.Fatal("unparsed, undispatched SQL reset the client count")
	}
	// LOCK TABLES is not a DDL AST node, but commits earlier InnoDB writes.
	run("UPDATE "+name+" SET value='lock_committed' WHERE id=1; LOCK TABLES "+name+" READ", manual.ID, true, "succeeded")
	current := status(manual)
	if current.NativeState != "unknown" || current.AffectedKnown {
		t.Fatal("non-DDL implicit commit became a known pending-change count")
	}
	if current.SQLSequence != "0" {
		t.Fatal("LOCK TABLES was confused with an ordinary counted statement")
	}
	readOutside(name, "lock_committed")
	run("UNLOCK TABLES", manual.ID, true, "succeeded")
	after := run("SELECT CONNECTION_ID()", manual.ID, false, "succeeded")
	if len(after.Result.Rows) != 1 || after.Result.Rows[0][0] == nil || *after.Result.Rows[0][0] != physicalID {
		t.Fatal("implicit commit replaced the pinned physical connection")
	}
	run("UPDATE "+name+" SET value='must_rollback' WHERE id=1", manual.ID, false, "succeeded")
	end(manual, false)
	readOutside(name, "lock_committed")
	manual = begin()
	run("UPDATE "+name+"_myisam SET value='persists_after_rollback' WHERE id=1", manual.ID, false, "succeeded")
	if status(manual).AffectedKnown {
		t.Fatal("MyISAM effects were described as known reversible pending writes")
	}
	end(manual, false)
	readOutside(name+"_myisam", "persists_after_rollback")
	// Drive the same ordered plan endpoints used by the real editor. Ordinary
	// SQL still passes exact preparation; end controls still require revision.
	script := "BEGIN; UPDATE " + name + " SET value='script_commit' WHERE id=1; BEGIN; UPDATE " + name + " SET value='script_rollback' WHERE id=1; ROLLBACK; SELECT value FROM " + name + " WHERE id=1;"
	var plan dbworkspace.SQLPlan
	if json.Unmarshal(request(token, "POST", base+"/sql-plan", map[string]any{"sql": script}, 200), &plan) != nil || !plan.HasControls || len(plan.Steps) != 6 {
		t.Fatal("native API did not preserve the ordered control plan")
	}
	for _, step := range plan.Steps {
		switch step.Kind {
		case "begin":
			if status(manual).State != "active" {
				manual = begin()
			}
			run(step.SQL, manual.ID, true, "succeeded")
		case "rollback":
			end(manual, false)
		case "sql":
			if status(manual).State == "active" {
				run(step.SQL, manual.ID, true, "succeeded")
			} else {
				run(step.SQL, 0, false, "succeeded")
			}
		default:
			t.Fatal("unexpected native script plan step", step.Kind)
		}
	}
	readOutside(name, "script_commit")
	t.Log("native manual API passed isolation, confirmation revision, repeated BEGIN, non-DDL commit and MyISAM rollback")
}
