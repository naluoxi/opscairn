package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// This connector exists only in a designated CT component test. All SQL and
// Service/auth/audit coordination are real. Its ordinary direct transport is
// not proof of the production gateway/TLS/cancellation-route contract, and no
// production entry point installs it.
type ctJDBCManualConnector struct {
	runtime *jdbcworker.Runtime
	opens   atomic.Int32
}

func (c *ctJDBCManualConnector) OpenManual(ctx, lifetime context.Context, actor *auth.User, connection dbworkspace.Connection, password string) (*jdbcworker.Session, error) {
	if lifetime.Err() != nil || actor == nil || actor.ID <= 0 || connection.ID <= 0 || connection.Version <= 0 || !connection.Gateway.Direct() || connection.Address != "127.0.0.1" || connection.Database != "opscairn_acceptance" || connection.Username != "opscairn_test" || connection.TLSMode != "require" || connection.Port != 3307 && connection.Port != 3308 && connection.Port != 3309 {
		return nil, dbworkspace.ErrJDBCAdmission
	}
	c.opens.Add(1)
	return c.runtime.Open(ctx, connection.JDBCDriverID, jdbcworker.OpenOptions{
		Engine: connection.Engine, Host: connection.Address, Port: connection.Port, Database: connection.Database, Username: connection.Username, Password: password, TLSMode: connection.TLSMode,
	})
}

func TestJDBCManualServiceCoordinationCT161(t *testing.T) {
	if os.Getenv("OPSCAIRN_JDBC_MANUAL_CT161") != "1" {
		t.Skip("dedicated CT161 manual Service coordination not selected")
	}
	db := terminalTestDB(t)
	ids, _ := idgen.New(986)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, password, err := audit.CreateUserWithRole(context.Background(), "jdbc-manual-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, err := audit.Authenticate(context.Background(), admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := audit.CreateUser(context.Background(), "jdbc-manual-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(context.Background(), user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	_, otherLogin, err := audit.Authenticate(context.Background(), user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	root := "/var/lib/opscairn-oracle-test/jdbc-stage1"
	store, err := jdbcworker.NewStore(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	jar := filepath.Join(root, "opscairn-jdbc-worker.jar")
	data, err := os.ReadFile(jar)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	config := jdbcworker.Config{Java: "/opt/oracle/product/26ai/dbhomeFree/jdk/bin/java", WorkerJar: jdbcworker.Artifact{Path: jar, SHA256: hex.EncodeToString(sum[:])}}
	runtime, err := jdbcworker.NewRuntime(store, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Close)
	connector := &ctJDBCManualConnector{runtime: runtime}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := dbworkspace.New(db, ids, vault, access, audit).WithJDBCDrivers(store).WithJDBCManualConnector(connector)
	t.Cleanup(service.CloseTransactions)
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithDatabase(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	request := func(login, method, path string, input any, expected int) []byte {
		t.Helper()
		body, _ := json.Marshal(input)
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: login})
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal("HTTP request failed")
		}
		defer response.Body.Close()
		payload, _ := io.ReadAll(response.Body)
		if response.StatusCode != expected {
			t.Fatalf("%s %s status %d want %d (body withheld)", method, path, response.StatusCode, expected)
		}
		return payload
	}
	for _, target := range []struct {
		engine, directory string
		port              int
	}{{"mariadb", "multidb-test", 3307}, {"mysql", "mysql-test", 3308}, {"mysql", "mysql57-test", 3309}} {
		t.Run(fmt.Sprint(target.port), func(t *testing.T) {
			private, err := os.ReadFile("/var/lib/opscairn-" + target.directory + "/test-private.json")
			if err != nil {
				t.Fatal("designated credentials missing")
			}
			var secret struct{ Username, Password, Database string }
			err = json.Unmarshal(private, &secret)
			clear(private)
			if err != nil || secret.Username != "opscairn_test" || secret.Database != "opscairn_acceptance" {
				t.Fatal("designated target mismatch")
			}
			release := target.engine + "-mariadb-3.5.11"
			options := jdbcworker.OpenOptions{Engine: target.engine, Host: "127.0.0.1", Port: target.port, Database: secret.Database, Username: secret.Username, Password: secret.Password, TLSMode: "require"}
			observer, err := runtime.Open(context.Background(), release, options)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close(context.Background())
			var cleanupRuntime *jdbcworker.Runtime
			name := fmt.Sprintf("JDBC_API_%d", time.Now().UnixNano())
			setup := func(statement string) jdbcworker.Result {
				t.Helper()
				r, err := observer.Execute(context.Background(), statement, nil, jdbcworker.Limits{})
				if err != nil {
					t.Fatalf("owned fixture SQL failed: %s vendor=%d", r.Code, r.VendorCode)
				}
				return r
			}
			setup("CREATE TABLE " + name + " (ID INT PRIMARY KEY,V INT) ENGINE=InnoDB")
			defer func() {
				service.CloseTransactions()
				if cleanupRuntime != nil {
					defer cleanupRuntime.Close()
				}
				setup("DROP TABLE " + name)
			}()
			setup("INSERT INTO " + name + " VALUES (1,10)")
			input := dbworkspace.Input{Name: "JDBC manual coordination", Engine: target.engine, Address: "127.0.0.1", Port: target.port, Database: secret.Database, Username: secret.Username, Password: &secret.Password, TLSMode: "require", JDBCDriverID: &release}
			var saved struct{ ID idgen.ID }
			if json.Unmarshal(request(adminToken, "POST", "/api/databases", input, 200), &saved) != nil || saved.ID == 0 {
				t.Fatal("connection not saved")
			}
			base := fmt.Sprintf("/api/databases/%d", saved.ID)
			grant := func(level authz.DatabaseAccess) {
				request(adminToken, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: user.ID, Access: level}}}, 204)
			}
			request(token, "POST", base+"/transactions", nil, 403)
			if target.engine != "oracle" {
				grant(authz.DatabaseReadOnly)
				request(token, "POST", base+"/transactions", nil, 403)
			}
			grant(authz.DatabaseReadWrite)
			request(token, "POST", base+"/executions", map[string]string{"sql": "SELECT 1"}, 503)
			request(token, "GET", base+"/metadata", nil, 503)
			begin := func() dbworkspace.Transaction {
				t.Helper()
				var view dbworkspace.Transaction
				if json.Unmarshal(request(token, "POST", base+"/transactions", nil, 201), &view) != nil || view.State != "active" || view.SQLSequence != "0" || view.AffectedKnown {
					t.Fatal("manual mode not established")
				}
				return view
			}
			status := func(id idgen.ID) dbworkspace.Transaction {
				t.Helper()
				var view dbworkspace.Transaction
				if json.Unmarshal(request(token, "GET", fmt.Sprintf("/api/database-transactions/%d", id), nil, 200), &view) != nil {
					t.Fatal("invalid status")
				}
				return view
			}
			prepare := func(id idgen.ID, statement string, confirmed bool) dbworkspace.Execution {
				t.Helper()
				e := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"transaction_id": id, "sql": statement}, 201))
				if e.RequiresConfirmation != confirmed {
					t.Fatal("exact confirmation policy changed")
				}
				return e
			}
			run := func(id idgen.ID, statement string, confirmed bool, want string) dbworkspace.Execution {
				t.Helper()
				e := prepare(id, statement, confirmed)
				path := fmt.Sprintf("/api/database-executions/%d/confirm", e.ID)
				request(otherLogin, "POST", path, map[string]string{"digest": e.Digest}, 409)
				request(token, "POST", path, map[string]string{"digest": "changed"}, 409)
				request(token, "POST", path, map[string]string{"digest": e.Digest}, 202)
				finished := waitNativeAPIExecution(t, request, token, e)
				if finished.Status != want || finished.Result == nil {
					t.Fatal("manual JDBC outcome mismatch", finished.Status)
				}
				request(token, "POST", path, map[string]string{"digest": e.Digest}, 409)
				return finished
			}
			value := func(e dbworkspace.Execution, column int) string {
				t.Helper()
				if len(e.Result.Rows) != 1 || len(e.Result.Rows[0]) <= column || e.Result.Rows[0][column] == nil {
					t.Fatal("result value missing")
				}
				return *e.Result.Rows[0][column]
			}
			end := func(item dbworkspace.Transaction, commit bool) {
				t.Helper()
				action := "rollback"
				if commit {
					action = "commit"
				}
				current := status(item.ID)
				path := fmt.Sprintf("/api/database-transactions/%d/%s", item.ID, action)
				request(token, "POST", path, map[string]any{"confirmed": false, "revision": current.Revision}, 400)
				request(token, "POST", path, map[string]any{"confirmed": true, "revision": current.Revision + 1}, 409)
				var ended dbworkspace.Transaction
				if json.Unmarshal(request(token, "POST", path, map[string]any{"confirmed": true, "revision": current.Revision}, 200), &ended) != nil || ended.Outcome != action+"_acknowledged" || ended.AffectedKnown {
					t.Fatal("end outcome overstated native effects")
				}
				var records int
				if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE target=$1 AND detail->>'transaction_outcome'=$2", fmt.Sprint(item.ID), ended.Outcome).Scan(&records); err != nil || records != 1 {
					t.Fatal("native outcome audit missing", err)
				}
			}
			manual := begin()
			request(otherLogin, "GET", fmt.Sprintf("/api/database-transactions/%d", manual.ID), nil, 404)
			original := value(run(manual.ID, "SELECT CONNECTION_ID()", false, "succeeded"), 0)
			if value(run(manual.ID, "SHOW SESSION STATUS LIKE 'Com_begin'", false, "succeeded"), 1) != "0" {
				t.Fatal("platform injected START/BEGIN")
			}
			run(manual.ID, "UPDATE "+name+" SET V=20 WHERE ID=1", false, "succeeded")
			if r := setup("SELECT V FROM " + name); string(r.Rows[0][0].Data) != "10" {
				t.Fatal("uncommitted write leaked")
			}
			beforeError := status(manual.ID).SQLSequence
			updatedBeforeError := status(manual.ID).UpdatedRows
			failed := run(manual.ID, "UPDATE "+name+" SET JDBC_MISSING_COLUMN=1", true, "unknown")
			if failed.Result.ErrorCode != "MYSQL-1054" || status(manual.ID).State != "active" || status(manual.ID).SQLSequence != beforeError || status(manual.ID).UpdatedRows != updatedBeforeError {
				t.Fatal("native error lost code or ended original session")
			}
			if value(run(manual.ID, "SELECT CONNECTION_ID()", false, "succeeded"), 0) != original {
				t.Fatal("physical connection changed")
			}
			run(manual.ID, "ALTER TABLE "+name+" ADD EXTRA INT", true, "succeeded")
			if status(manual.ID).SQLSequence != "0" {
				t.Fatal("DDL did not reset SQL segment count")
			}
			run(manual.ID, "UPDATE "+name+" SET V=30 WHERE ID=1", false, "succeeded")
			end(manual, false)
			if r := setup("SELECT V FROM " + name); string(r.Rows[0][0].Data) != "20" {
				t.Fatal("native DDL/rollback effect changed")
			}
			manual = begin()
			run(manual.ID, "UPDATE "+name+" SET V=40 WHERE ID=1", false, "succeeded")
			end(manual, true)
			if r := setup("SELECT V FROM " + name); string(r.Rows[0][0].Data) != "40" {
				t.Fatal("native commit effect missing")
			}
			manual = begin()
			bounded := run(manual.ID, "SELECT REPEAT('x',70000)", true, "succeeded")
			if !bounded.Result.Truncated || len(value(bounded, 0)) != dbworkspace.MaxCellBytes {
				t.Fatal("manual JDBC result cap was lost")
			}
			run(manual.ID, "BEGIN", true, "succeeded")
			if value(run(manual.ID, "SHOW SESSION STATUS LIKE 'Com_begin'", false, "succeeded"), 1) != "1" {
				t.Fatal("user BEGIN was rewritten or executed twice")
			}
			end(manual, false)
			if target.port == 3309 {
				exerciseJDBCCancelAndLease(t, request, token, base, begin, status, connector, db, observer)
				manual = begin()
				prepared := prepare(manual.ID, "UPDATE "+name+" SET V=99 WHERE ID=1", true)
				before := connector.opens.Load()
				input.Name, input.Password = "configuration changed during JDBC session", nil
				request(adminToken, "PUT", base, input, 200)
				request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", prepared.ID), map[string]string{"digest": prepared.Digest}, 409)
				waitJDBCTransactionClosed(t, db, manual.ID)
				if connector.opens.Load() != before || string(setup("SELECT V FROM " + name).Rows[0][0].Data) != "40" {
					t.Fatal("configuration change dispatched or reopened old SQL")
				}
				manual = begin()
				physical := value(run(manual.ID, "SELECT CONNECTION_ID()", false, "succeeded"), 0)
				sleep := prepare(manual.ID, "SELECT SLEEP(10)", true)
				request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", sleep.ID), map[string]string{"digest": sleep.Digest}, 202)
				waitJDBCSleepDispatch(t, observer, physical)
				before = connector.opens.Load()
				grant(authz.DatabaseReadOnly)
				request(token, "GET", fmt.Sprintf("/api/database-transactions/%d", manual.ID), nil, 403)
				waitJDBCTransactionClosed(t, db, manual.ID)
				grant(authz.DatabaseReadWrite)
				finished := waitNativeAPIExecution(t, request, token, sleep)
				if finished.Status != "unknown" || connector.opens.Load() != before {
					t.Fatal("in-flight revocation replayed SQL or claimed a known outcome")
				}
				manual = begin()
				physical = value(run(manual.ID, "SELECT CONNECTION_ID()", false, "succeeded"), 0)
				sleep = prepare(manual.ID, "SELECT SLEEP(10)", true)
				request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", sleep.ID), map[string]string{"digest": sleep.Digest}, 202)
				waitJDBCSleepDispatch(t, observer, physical)
				before = connector.opens.Load()
				runtime.Close() // Ordinary owned worker-loss test, not query cancellation.
				waitJDBCTransactionClosed(t, db, manual.ID)
				finished = waitNativeAPIExecution(t, request, token, sleep)
				if finished.Status != "unknown" || connector.opens.Load() != before || status(manual.ID).State != "unknown" {
					t.Fatal("worker loss restored an original handle or lost unknown status")
				}
				var pendingCleanup int
				if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE target=$1 AND action='database.transaction.cleanup' AND detail->>'reason_code'='cleanup_pending'", fmt.Sprint(manual.ID)).Scan(&pendingCleanup); err != nil || pendingCleanup != 1 {
					t.Fatal("unconfirmed original-handle cleanup was not audited", err)
				}
				// This separate explicit fixture connection only drops the owned
				// table. It never restores a Service handle or replays user SQL.
				cleanupRuntime, err = jdbcworker.NewRuntime(store, config)
				if err != nil {
					t.Fatal(err)
				}
				observer, err = cleanupRuntime.Open(context.Background(), release, options)
				if err != nil {
					t.Fatal("owned fixture cleanup connection unavailable", err)
				}
			}
			if target.engine != "oracle" {
				grant(authz.DatabaseReadOnly)
				request(token, "POST", base+"/transactions", nil, 403)
			}
			t.Log("real manual Service coordination passed: fixed connection, ACL/login/digest/revision, native error/DDL/count, commit/rollback and audit")
		})
	}
}

func exerciseJDBCCancelAndLease(t *testing.T, request func(string, string, string, any, int) []byte, token, base string, begin func() dbworkspace.Transaction, status func(idgen.ID) dbworkspace.Transaction, connector *ctJDBCManualConnector, platform *sql.DB, observer *jdbcworker.Session) {
	t.Helper()
	manual := begin()
	identity := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"transaction_id": manual.ID, "sql": "SELECT CONNECTION_ID()"}, 201))
	request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", identity.ID), map[string]string{"digest": identity.Digest}, 202)
	identified := waitNativeAPIExecution(t, request, token, identity)
	if identified.Result == nil || len(identified.Result.Rows) != 1 || identified.Result.Rows[0][0] == nil {
		t.Fatal("cancel target identity unavailable")
	}
	before := connector.opens.Load()
	e := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"transaction_id": manual.ID, "sql": "SELECT SLEEP(10)"}, 201))
	request(token, "POST", fmt.Sprintf("/api/database-executions/%d/confirm", e.ID), map[string]string{"digest": e.Digest}, 202)
	waitJDBCSleepDispatch(t, observer, *identified.Result.Rows[0][0])
	request(token, "POST", fmt.Sprintf("/api/database-executions/%d/cancel", e.ID), nil, 202)
	finished := waitNativeAPIExecution(t, request, token, e)
	if finished.Status == "succeeded" || connector.opens.Load() != before {
		t.Fatal("cancel replayed/reopened or claimed success")
	}
	manual = begin()
	deadline := time.Now().Add(dbworkspace.TransactionReconnectGrace + 8*time.Second)
	for time.Now().Before(deadline) {
		view := status(manual.ID)
		if view.State == "expired" {
			if view.Outcome != "rollback_acknowledged" {
				t.Fatal("idle lease lost rollback acknowledgement")
			}
			var records int
			if err := platform.QueryRow("SELECT count(*) FROM audit_logs WHERE target=$1 AND action='database.transaction.expired'", fmt.Sprint(manual.ID)).Scan(&records); err != nil {
				t.Fatal("lease cleanup audit unavailable", err)
			}
			if records == 0 {
				time.Sleep(250 * time.Millisecond)
				continue
			}
			if records != 1 {
				t.Fatal("lease cleanup audit duplicated")
			}
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("JDBC lease did not expire")
}

func waitJDBCSleepDispatch(t *testing.T, observer *jdbcworker.Session, physical string) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	for ctx.Err() == nil {
		result, err := observer.Execute(ctx, "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID=? AND INFO='SELECT SLEEP(10)'", []jdbcworker.Parameter{{Kind: jdbcworker.Text, Data: []byte(physical)}}, jdbcworker.Limits{})
		if err != nil {
			t.Fatal("could not observe owned ordinary SQL dispatch", err)
		}
		if len(result.Rows) == 1 && string(result.Rows[0][0].Data) == "1" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("owned statement was not observed in flight")
}

func waitJDBCTransactionClosed(t *testing.T, platform *sql.DB, id idgen.ID) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var records int
		if err := platform.QueryRow("SELECT count(*) FROM audit_logs WHERE target=$1 AND action IN ('database.transaction.expired','database.transaction.unknown')", fmt.Sprint(id)).Scan(&records); err != nil {
			t.Fatal("transaction outcome audit unavailable", err)
		}
		if records == 1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("original transaction did not close with a durable outcome")
}
