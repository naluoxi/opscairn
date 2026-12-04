package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

// This test requires a disposable direct target, separate from the platform DB.
// It never reuses platform credentials or connects plaintext to a public host.
// Counts intentionally serialize as strings; normalize only in test decoding,
// because production response DTOs are not request types.
func decodeDatabaseExecution(t *testing.T, body []byte) dbworkspace.Execution {
	t.Helper()
	numeric := regexp.MustCompile(`"affected":"(-?[0-9]+)"`).ReplaceAll(body, []byte(`"affected":$1`))
	var item dbworkspace.Execution
	if err := json.Unmarshal(numeric, &item); err != nil {
		t.Fatal("invalid execution response", err)
	}
	return item
}

func TestDatabaseWorkspace(t *testing.T) {
	testDatabaseWorkspace(t, false)
}

func TestNativeDatabaseWorkspace(t *testing.T) {
	if os.Getenv("OPSCAIRN_NATIVE_DATABASE_CT161") != "1" {
		t.Skip("dedicated CT161 native workspace not selected")
	}
	testDatabaseWorkspace(t, true)
}

func testDatabaseWorkspace(t *testing.T, nativeOnly bool) {
	targetDSN := os.Getenv("OPSCAIRN_DATABASE_TEST_DSN")
	if targetDSN == "" {
		t.Skip("no disposable database target configured")
	}
	cfg, err := pgx.ParseConfig(targetDSN)
	if err != nil || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") {
		t.Fatal("test target must be a disposable loopback database")
	}
	target := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { target.Close() })
	targetSchema := fmt.Sprintf("database_probe_%d", time.Now().UnixNano())
	probe := targetSchema + ".workspace_probe"
	emptySchema := targetSchema + "_empty"
	if _, err := target.Exec("CREATE SCHEMA " + emptySchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { target.Exec("DROP SCHEMA " + emptySchema) })
	if _, err := target.Exec("CREATE SCHEMA " + targetSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Exec("CREATE TABLE " + probe + " (id integer PRIMARY KEY, value text)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { target.Exec("DROP SCHEMA " + targetSchema + " CASCADE") })
	db := terminalTestDB(t)
	ids, _ := idgen.New(989)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, adminPassword, _ := audit.CreateUserWithRole(context.Background(), "database-admin", "admin")
	operator, password, _ := audit.CreateUser(context.Background(), "database-user")
	other, otherPassword, _ := audit.CreateUser(context.Background(), "database-other")
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := dbworkspace.New(db, ids, vault, access, audit)
	t.Cleanup(service.CloseTransactions)
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithDatabase(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	request := func(token, method, path string, input any, expected int) []byte {
		t.Helper()
		encoded, _ := json.Marshal(input)
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(encoded))
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != expected {
			t.Fatalf("%s %s got %d want %d (body withheld)", method, path, res.StatusCode, expected)
		}
		if bytes.Contains(body, []byte(cfg.Password)) && cfg.Password != "" {
			t.Fatal("password leaked")
		}
		return body
	}
	login := func(name, password string) string {
		t.Helper()
		_, token, err := audit.Authenticate(context.Background(), name, password)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	adminToken := login(admin.Username, adminPassword)
	token := login(operator.Username, password)
	otherToken := login(other.Username, otherPassword)
	request("", "GET", "/api/databases", nil, 401)
	input := dbworkspace.Input{Name: "disposable", Engine: "postgres", Address: cfg.Host, Port: int(cfg.Port), Database: cfg.Database, Username: cfg.User, TLSMode: "disable", Password: &cfg.Password}
	// Configuration/admission checks never dispatch SQL to these deliberately
	// unused endpoints. Actual native driver tests use only the dedicated CT161.
	{
		for _, engine := range []string{"mysql", "mariadb", "oracle"} {
			candidate := input
			candidate.Engine, candidate.Address, candidate.Port = engine, "127.0.0.1", 1
			candidate.Database = "opscairn_acceptance"
			var saved struct {
				ID idgen.ID `json:"id"`
			}
			json.Unmarshal(request(adminToken, "POST", "/api/databases", candidate, 200), &saved)
			endpoint := fmt.Sprintf("/api/databases/%d", saved.ID)
			request(token, "POST", endpoint+"/executions", map[string]any{"sql": "UPDATE t SET value=1"}, 403)
			if engine == "oracle" {
				request(adminToken, "PUT", endpoint+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: operator.ID, Access: authz.DatabaseReadOnly}}}, 400)
				request(token, "GET", endpoint+"/metadata", nil, 403)
				request(token, "POST", endpoint+"/executions", map[string]any{"sql": "SELECT 1 FROM SYS.DUAL"}, 403)
			}
			request(adminToken, "PUT", endpoint+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: operator.ID, Access: authz.DatabaseReadWrite}}}, 204)
			prepared := decodeDatabaseExecution(t, request(token, "POST", endpoint+"/executions", map[string]any{"sql": "UPDATE t SET value=1"}, 201))
			if !prepared.RequiresConfirmation || prepared.ID == 0 {
				t.Fatal("write lost immutable manual confirmation")
			}
			executionPath := fmt.Sprintf("/api/database-executions/%d/confirm", prepared.ID)
			request(otherToken, "POST", executionPath, map[string]string{"digest": prepared.Digest}, 409)
			request(token, "POST", executionPath, map[string]string{"digest": "changed"}, 409)
			candidate.Name = "configuration changed"
			request(adminToken, "PUT", endpoint, candidate, 200)
			request(token, "POST", executionPath, map[string]string{"digest": prepared.Digest}, 409)
			if engine == "oracle" {
				candidate.OracleMode, candidate.OracleClient = "thick", "uninstalled-profile"
				request(adminToken, "PUT", endpoint, candidate, 400)
				candidate.OracleMode, candidate.OracleClient = "thin", ""
				candidate.Database = "FREEPDB1)(HOST=other.invalid)"
				request(adminToken, "PUT", endpoint, candidate, 400)
				request(token, "POST", endpoint+"/executions", map[string]any{"sql": "BEGIN COMMIT; END;"}, 400)
			}
			request(adminToken, "DELETE", endpoint, nil, 204)
		}
	}
	exerciseNativeDatabaseWorkspace(t, request, adminToken, token, operator.ID, db, func(id idgen.ID, version idgen.Long, statement string) (dbworkspace.Result, error) {
		return service.QueryReadOnly(context.Background(), operator, token, id, version, statement)
	})
	if nativeOnly {
		return
	}
	request(token, "POST", "/api/databases", input, 403)
	var created struct {
		ID idgen.ID `json:"id"`
	}
	json.Unmarshal(request(adminToken, "POST", "/api/databases", input, 200), &created)
	base := fmt.Sprintf("/api/databases/%d", created.ID)
	request(token, "POST", base+"/test", nil, 403)
	var observed string
	if err := target.QueryRow("SHOW server_version").Scan(&observed); err != nil {
		t.Fatal(err)
	}
	expected, _, _ := strings.Cut(observed, " ")
	var tested dbworkspace.ConnectionTest
	if err := json.Unmarshal(request(adminToken, "POST", base+"/test", nil, 200), &tested); err != nil || !tested.OK || expected == "" || tested.ServerVersion != expected {
		t.Fatal("connection test did not return the target's server version", tested, err)
	}
	input.TLSMode = "require"
	request(adminToken, "PUT", base, input, 200)
	request(adminToken, "POST", base+"/test", nil, 200)
	input.TLSMode = "verify-full"
	request(adminToken, "PUT", base, input, 200)
	request(adminToken, "POST", base+"/test", nil, 502)
	input.TLSMode = "require"
	request(adminToken, "PUT", base, input, 200)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	noPlaintext := make(chan bool, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			noPlaintext <- false
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		packet := make([]byte, 8)
		_, err = io.ReadFull(conn, packet)
		if err != nil {
			noPlaintext <- false
			return
		}
		if !bytes.Equal(packet, []byte{0, 0, 0, 8, 4, 210, 22, 47}) {
			noPlaintext <- false
			return
		}
		conn.Write([]byte{'N'})
		probe := make([]byte, 1)
		n, _ := conn.Read(probe)
		noPlaintext <- n == 0
	}()
	rejected := input
	rejected.Port = listener.Addr().(*net.TCPAddr).Port
	var rejecting struct {
		ID idgen.ID `json:"id"`
	}
	json.Unmarshal(request(adminToken, "POST", "/api/databases", rejected, 200), &rejecting)
	rejectingPath := fmt.Sprintf("/api/databases/%d", rejecting.ID)
	request(adminToken, "POST", rejectingPath+"/test", nil, 502)
	if !<-noPlaintext {
		t.Fatal("TLS require fell back to plaintext")
	}
	request(adminToken, "DELETE", rejectingPath, nil, 204)

	if string(request(token, "GET", "/api/databases", nil, 200)) != "[]" {
		t.Fatal("ungranted database listed")
	}
	request(token, "GET", base+"/metadata", nil, 403)
	grants := func(sql bool) {
		level := authz.DatabaseReadOnly
		if sql {
			level = authz.DatabaseReadWrite
		}
		request(adminToken, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: operator.ID, Access: level}}}, 204)
	}
	grants(false)
	request(token, "GET", base+"/query-workspace", nil, 200)
	request(token, "POST", base+"/transactions", nil, 403)
	request(token, "POST", base+"/executions", map[string]any{"sql": "SELECT 1; UPDATE " + probe + " SET value='denied'"}, 400)
	var discovered struct {
		Rows [][]*string `json:"rows"`
	}
	if err := json.Unmarshal(request(token, "GET", base+"/metadata?kind=schemas", nil, 200), &discovered); err != nil {
		t.Fatal(err)
	}
	foundEmpty := false
	for _, row := range discovered.Rows {
		if len(row) > 0 && row[0] != nil && *row[0] == emptySchema {
			foundEmpty = true
		}
	}
	if !foundEmpty {
		t.Fatal("empty schema was not discovered")
	}
	var tables dbworkspace.Result
	json.Unmarshal(request(token, "GET", base+"/metadata", nil, 200), &tables)
	found := false
	for _, row := range tables.Rows {
		if row[0] != nil && *row[0] == targetSchema && row[1] != nil && *row[1] == "workspace_probe" {
			found = true
		}
	}
	if !found {
		t.Fatal("automatic schema discovery missed table")
	}
	request(token, "GET", base+"/metadata?kind=columns&schema="+targetSchema+"&table=workspace_probe", nil, 200)
	request(token, "GET", base+"/metadata?kind=indexes&schema="+targetSchema+"&table=workspace_probe", nil, 200)
	request(token, "GET", base+"/metadata?kind=arbitrary", nil, 400)
	grants(true)
	t.Run("private SQL worksheets", func(t *testing.T) {
		endpoint := base + "/query-workspace"
		input := map[string]any{"owner_id": operator.ID, "active": "one", "tabs": []dbworkspace.QueryDraft{
			{ID: "one", Title: "检查", SQL: "SELECT 'draft-marker'"},
			{ID: "two", Title: "收起", SQL: "SELECT 2", Closed: true},
		}}
		request("", "GET", endpoint, nil, 401)
		request(otherToken, "GET", endpoint, nil, 403)
		request(token, "PUT", endpoint, input, 200)
		request(token, "PUT", endpoint, input, 409)
		var w dbworkspace.QueryWorkspace
		if err := json.Unmarshal(request(token, "GET", endpoint, nil, 200), &w); err != nil || w.Revision != 1 || len(w.Tabs) != 2 || !w.Tabs[1].Closed {
			t.Fatal("saved worksheets did not round trip")
		}
		if bytes.Contains(request(adminToken, "GET", endpoint, nil, 200), []byte("draft-marker")) {
			t.Fatal("drafts crossed accounts")
		}
		request(adminToken, "PUT", endpoint, input, 403)
		request(adminToken, "GET", fmt.Sprintf("%s?owner_id=%d", endpoint, operator.ID), nil, 403)
		input["revision"] = 1
		input["active"] = "two"
		request(token, "PUT", endpoint, input, 400)
		input["active"] = ""
		input["tabs"] = []dbworkspace.QueryDraft{}
		request(token, "PUT", endpoint, input, 200)
		var data []byte
		if err := db.QueryRow("SELECT ciphertext FROM database_query_workspaces WHERE user_id=$1", operator.ID).Scan(&data); err != nil || json.Valid(data) {
			t.Fatal("expected encrypted worksheet document")
		}
	})

	prepare := func(statement string, command bool) dbworkspace.Execution {
		t.Helper()
		statement = strings.ReplaceAll(statement, "public.workspace_probe", probe)
		item := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"sql": statement, "command": command}, 201))
		if item.ID == 0 || item.Digest == "" {
			t.Fatal("missing prepared identity")
		}
		return item
	}
	path := func(item dbworkspace.Execution) string { return fmt.Sprintf("/api/database-executions/%d", item.ID) }
	confirm := func(item dbworkspace.Execution) {
		request(token, "POST", path(item)+"/confirm", map[string]string{"digest": item.Digest}, 202)
	}
	wait := func(item dbworkspace.Execution, expected string) dbworkspace.Execution {
		t.Helper()
		deadline := time.Now().Add(38 * time.Second)
		for time.Now().Before(deadline) {
			current := decodeDatabaseExecution(t, request(token, "GET", path(item), nil, 200))
			if current.Status != "running" {
				if current.Status != expected {
					t.Fatalf("execution state got %s want %s", current.Status, expected)
				}
				return current
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("execution did not finish")
		return item
	}
	rejectNativeReturning := func(statement string, transaction idgen.ID) {
		t.Helper()
		payload := map[string]any{"sql": strings.ReplaceAll(statement, "public.workspace_probe", probe)}
		if transaction != 0 {
			payload["transaction_id"] = transaction
		}
		var body map[string]string
		if json.Unmarshal(request(token, "POST", base+"/executions", payload, 400), &body) != nil || body["code"] != "sql_returning_unsupported" || body["error"] != dbworkspace.ErrSQLReturningUnsupported.Error() {
			t.Fatal("legacy native RETURNING lost its explicit no-dispatch rejection")
		}
	}
	write := prepare("INSERT INTO public.workspace_probe VALUES(1,'private-row-literal')", true)
	if write.RequiresConfirmation {
		t.Fatal("ordinary INSERT requested human confirmation")
	}
	var count int
	target.QueryRow("SELECT count(*) FROM " + probe).Scan(&count)
	if count != 0 {
		t.Fatal("prepare executed SQL")
	}
	request(otherToken, "GET", path(write), nil, 404)
	request(otherToken, "POST", path(write)+"/confirm", map[string]string{"digest": write.Digest}, 409)
	request(token, "POST", path(write)+"/confirm", map[string]string{"digest": "changed"}, 409)
	confirm(write)
	if got := wait(write, "succeeded"); got.Result == nil || got.Result.Affected != 1 {
		t.Fatal("write did not report one affected row")
	}
	request(token, "POST", path(write)+"/confirm", map[string]string{"digest": write.Digest}, 409)
	read := prepare("SELECT id,value,NULL::text FROM public.workspace_probe", false)
	if read.RequiresConfirmation {
		t.Fatal("ordinary SELECT requested write confirmation")
	}
	confirm(read)
	got := wait(read, "succeeded")
	if got.Result == nil || len(got.Result.Rows) != 1 || got.Result.Rows[0][2] != nil {
		t.Fatal("row or NULL handling failed")
	}
	update := prepare("UPDATE public.workspace_probe SET value=value WHERE id=1", false)
	confirm(update)
	got = wait(update, "succeeded")
	if got.Result == nil || got.Result.CommandTag != "UPDATE 1" || got.Result.Affected != 1 || len(got.Result.Columns) != 0 {
		t.Fatal("automatic command result lost its affected count")
	}
	t.Run("execution history", func(t *testing.T) {
		const suffix = "/execution-history"
		history := base + suffix
		detail := fmt.Sprintf("%s/%d", history, read.ID)
		neverRan := prepare("SELECT 'preparation-only'", false)
		request(token, "GET", fmt.Sprintf("%s/%d", history, neverRan.ID), nil, 404)
		request(token, "GET", history+"?before=invalid", nil, 400)
		freshLogin := login(operator.Username, password)
		var page dbworkspace.HistoryPage
		if err := json.Unmarshal(request(freshLogin, "GET", history, nil, 200), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) != 3 || page.Entries[0].ID != update.ID || page.Entries[1].ID != read.ID ||
			page.Entries[1].StartedAt == nil || page.Entries[1].ElapsedMS == nil || page.Entries[1].Status != "succeeded" {
			t.Fatal("history lost dispatch order, timing, or included an unexecuted request")
		}
		var sqlBody map[string]string
		if err := json.Unmarshal(request(freshLogin, "GET", detail, nil, 200), &sqlBody); err != nil ||
			len(sqlBody) != 1 || sqlBody["sql"] != "SELECT id,value,NULL::text FROM "+probe {
			t.Fatal("history detail did not return only the original SQL")
		}
		if err := json.Unmarshal(request(token, "GET", fmt.Sprintf("%s?before=%d", history, read.ID), nil, 200), &page); err != nil ||
			len(page.Entries) != 1 || page.Entries[0].ID != write.ID {
			t.Fatal("history cursor skipped or duplicated entries")
		}
		if string(request(adminToken, "GET", history, nil, 200)) != `{"entries":[],"more":false}` {
			t.Fatal("admin saw another user's SQL")
		}
		request(adminToken, "GET", detail, nil, 404)
		wrongOwner := fmt.Sprintf("?owner_id=%d", admin.ID)
		request(freshLogin, "GET", history+wrongOwner, nil, 403)
		request(freshLogin, "GET", detail+wrongOwner, nil, 403)
		otherDB := input
		otherDB.Name = "second history asset"
		var separate struct{ ID idgen.ID }
		if err := json.Unmarshal(request(adminToken, "POST", "/api/databases", otherDB, 200), &separate); err != nil {
			t.Fatal(err)
		}
		otherPath := fmt.Sprintf("/api/databases/%d", separate.ID)
		request(adminToken, "PUT", otherPath+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: operator.ID, Access: authz.DatabaseReadWrite}}}, 204)
		request(freshLogin, "GET", fmt.Sprintf("%s%s/%d", otherPath, suffix, read.ID), nil, 404)
		request(adminToken, "DELETE", otherPath, nil, 204)
		request(otherToken, "GET", detail, nil, 403)
		grants(false)
		if string(request(freshLogin, "GET", history, nil, 200)) != `{"entries":[],"more":false}` {
			t.Fatal("read-only grant exposed history from read-write execution")
		}
		request(freshLogin, "GET", detail, nil, 404)
		request(adminToken, "PUT", base+"/grants", map[string]any{"grants": []authz.DatabaseGrant{}}, 204)
		request(freshLogin, "GET", history, nil, 403)
		request(freshLogin, "GET", detail, nil, 403)
		grants(true)

		// Insert a newer execution between page reads. A time/ID cursor must
		// neither repeat these new entries nor lose the older ones.
		for i := 0; i < 18; i++ {
			item := prepare(fmt.Sprintf("SELECT %d", i), false)
			confirm(item)
			wait(item, "succeeded")
		}
		if err := json.Unmarshal(request(token, "GET", history, nil, 200), &page); err != nil || !page.More || len(page.Entries) != 20 {
			t.Fatal("expected a full first page with a continuation")
		}
		last := page.Entries[len(page.Entries)-1].ID
		unrelated := prepare("SELECT 101", false)
		confirm(unrelated)
		wait(unrelated, "succeeded")
		if err := json.Unmarshal(request(token, "GET", fmt.Sprintf("%s?before=%d", history, last), nil, 200), &page); err != nil ||
			page.More || len(page.Entries) != 1 || page.Entries[0].ID != write.ID {
			t.Fatal("new executions changed the next page")
		}

		// An old manual batch stopped at the second statement. The execution
		// ledger distinguishes this from a wholly undispatched expiration.
		partial := prepare("SELECT 1; SELECT 2", false)
		if _, err := db.Exec(`UPDATE database_executions SET status='expired',dispatched_at=now(),
			result_summary='{"statement_count":1,"elapsed_ms":2}' WHERE id=$1`, partial.ID); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(request(token, "GET", history, nil, 200), &page); err != nil ||
			len(page.Entries) == 0 || page.Entries[0].ID != partial.ID || page.Entries[0].Status != "partial" {
			t.Fatal("partially dispatched batch missing from history")
		}

		grants(false)
		guardedRead := prepare("SELECT 42", false)
		confirm(guardedRead)
		wait(guardedRead, "succeeded")
		if err := json.Unmarshal(request(freshLogin, "GET", history, nil, 200), &page); err != nil ||
			len(page.Entries) != 1 || page.Entries[0].ID != guardedRead.ID {
			t.Fatal("read-only history must show only guarded executions")
		}
		request(freshLogin, "GET", fmt.Sprintf("%s/%d", history, guardedRead.ID), nil, 200)
		grants(true)
	})
	rejectNativeReturning("UPDATE public.workspace_probe SET value='blocked-returning' WHERE id=1 RETURNING id", 0)
	rejectNativeReturning("UPDATE public.workspace_probe SET value='blocked-prefix' WHERE id=1; DELETE FROM public.workspace_probe RETURNING id", 0)
	var unchanged string
	if err := target.QueryRow("SELECT value FROM " + probe + " WHERE id=1").Scan(&unchanged); err != nil || unchanged != "private-row-literal" {
		t.Fatal("rejected native RETURNING dispatched SQL or its preceding batch statement", err)
	}
	if _, err := target.Exec("CREATE FUNCTION " + targetSchema + ".try_write() RETURNS integer LANGUAGE plpgsql VOLATILE AS $$ BEGIN INSERT INTO " + probe + " VALUES(7,'blocked'); RETURN 7; END $$"); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Exec("CREATE VIEW " + targetSchema + ".side_effect_view AS SELECT " + targetSchema + ".try_write() AS value"); err != nil {
		t.Fatal(err)
	}
	hiddenWrite := prepare("SELECT * FROM "+targetSchema+".side_effect_view", false)
	if hiddenWrite.RequiresConfirmation {
		t.Fatal("ordinary view query did not use read-only path")
	}
	confirm(hiddenWrite)
	guarded := wait(hiddenWrite, "unknown")
	if guarded.Result == nil || guarded.Result.ErrorCode != "25006" {
		t.Fatal("native read-only transaction did not reject hidden write")
	}
	if err := target.QueryRow("SELECT count(*) FROM " + probe + " WHERE id=7").Scan(&count); err != nil || count != 0 {
		t.Fatal("read-only query wrote data")
	}

	bounded := prepare("SELECT generate_series(1,1000)", false)
	confirm(bounded)
	got = wait(bounded, "succeeded")
	if !got.Result.Truncated || len(got.Result.Rows) != 500 {
		t.Fatal("row limit failed")
	}
	large := prepare("SELECT repeat('x',100000)", false)
	confirm(large)
	got = wait(large, "succeeded")
	if !got.Result.Truncated || len(*got.Result.Rows[0][0]) > dbworkspace.MaxCellBytes {
		t.Fatal("cell limit failed")
	}
	cancelled := prepare("SELECT pg_sleep(10)", false)
	confirm(cancelled)
	time.Sleep(150 * time.Millisecond)
	request(token, "POST", path(cancelled)+"/cancel", nil, 202)
	wait(cancelled, "unknown")
	expired := prepare("SELECT 1", false)
	request(token, "POST", path(expired)+"/cancel", nil, 202)
	request(token, "POST", path(expired)+"/confirm", map[string]string{"digest": expired.Digest}, 409)
	stale := prepare("SELECT 1", false)
	input.Password = nil
	request(adminToken, "PUT", base, input, 200)
	request(token, "POST", path(stale)+"/confirm", map[string]string{"digest": stale.Digest}, 409)
	revoked := prepare("SELECT 1", false)
	grants(false)
	request(token, "POST", path(revoked)+"/confirm", map[string]string{"digest": revoked.Digest}, 403)
	grants(true)
	auditFailure := prepare("INSERT INTO public.workspace_probe VALUES(2,'must-not-run')", true)
	db.Exec("ALTER TABLE audit_logs RENAME TO audit_logs_unavailable")
	request(token, "POST", path(auditFailure)+"/confirm", map[string]string{"digest": auditFailure.Digest}, 503)
	db.Exec("ALTER TABLE audit_logs_unavailable RENAME TO audit_logs")
	target.QueryRow("SELECT count(*) FROM " + probe + " WHERE id=2").Scan(&count)
	if count != 0 {
		t.Fatal("audit failure dispatched SQL")
	}
	multiple := prepare("SELECT id FROM public.workspace_probe; UPDATE public.workspace_probe SET value=value WHERE id=1; SELECT value FROM public.workspace_probe", false)
	if multiple.RequiresConfirmation {
		t.Fatal("bounded UPDATE mixed with ordinary reads requested confirmation")
	}
	unfiltered := prepare("SELECT id FROM public.workspace_probe; DELETE FROM public.workspace_probe", false)
	if !unfiltered.RequiresConfirmation || !unfiltered.UnfilteredWrite {
		t.Fatal("unfiltered DELETE did not require confirmation of the full batch")
	}
	confirm(multiple)
	got = wait(multiple, "succeeded")
	if got.Result.TransactionState != "committed" || len(got.Result.ResultSets) != 3 || got.Result.ResultSets[1].CommandTag != "UPDATE 1" || got.Result.UpdatedRows != "1" {
		t.Fatal("mixed script lost ordered results or commit evidence")
	}
	failedBatch := prepare("SELECT 1; INSERT INTO public.workspace_probe VALUES(4,'rolled-back'); SELECT 1/0; INSERT INTO public.workspace_probe VALUES(5,'not-run')", false)
	confirm(failedBatch)
	got = wait(failedBatch, "unknown")
	if got.Result.TransactionState != "rolled_back" || len(got.Result.ResultSets) != 3 || got.Result.ResultSets[2].ErrorCode != "22012" {
		t.Fatal("failed batch did not retain earlier results and the failing statement")
	}
	target.QueryRow("SELECT count(*) FROM " + probe + " WHERE id IN (4,5)").Scan(&count)
	if count != 0 {
		t.Fatal("failed script left writes or ran later statements")
	}
	transactionControl := prepare("BEGIN; INSERT INTO public.workspace_probe VALUES(3,'must-not-run'); COMMIT", false)
	confirm(transactionControl)
	got = wait(transactionControl, "unknown")
	if got.Result.ErrorCode != "42601" {
		t.Fatal("unmanaged transaction-control script was split and dispatched")
	}

	t.Run("result edits use the authorized snapshot and roll back a conflicting batch", func(t *testing.T) {
		table := targetSchema + ".edit_probe"
		if _, err := target.Exec("CREATE TABLE " + table + " (site int, id int, note text, PRIMARY KEY(site,id)); INSERT INTO " + table + " VALUES(1,1,'one'),(1,2,'two')"); err != nil {
			t.Fatal(err)
		}
		prepared := prepare("SELECT id AS label, note, site FROM "+table+" ORDER BY id", false)
		confirm(prepared)
		result := wait(prepared, "succeeded").Result
		if len(result.ResultSets) == 1 {
			result = &result.ResultSets[0]
		}
		if result.Grid == nil {
			t.Fatal("missing page locator")
		}
		data := dbworkspace.GridInput{Page: result.Grid.ID, Statement: result.Grid.Statement}
		prefix := path(prepared) + "/grid/"
		var state dbworkspace.GridState
		if err := json.Unmarshal(request(token, "POST", prefix+"inspect", data, 200), &state); err != nil || len(state.Writable) != 1 || state.Writable[0] != 1 {
			t.Fatal("composite keys must be present and immutable", state)
		}
		data.Generation = state.Generation
		updated := "new"
		data.Changes = []dbworkspace.GridChange{{Row: 0, Cells: map[int]*string{1: &updated}}, {Row: 1, Cells: map[int]*string{1: &updated}}}
		request(otherToken, "POST", prefix+"save", data, 404)
		request(login(operator.Username, password), "POST", prefix+"save", data, 404)
		grants(false)
		request(token, "POST", prefix+"save", data, 403)
		grants(true)
		if _, err := target.Exec("UPDATE " + table + " SET note='external' WHERE id=2"); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(request(token, "POST", prefix+"save", data, 409), []byte("grid_conflict")) {
			t.Fatal("wrong conflict code")
		}
		var note string
		if err := target.QueryRow("SELECT note FROM " + table + " WHERE id=1").Scan(&note); err != nil || note != "one" {
			t.Fatal("partial batch persisted", err)
		}
		data.Changes = data.Changes[:1]
		if !bytes.Contains(request(token, "POST", prefix+"save", data, 409), []byte("grid_stale")) {
			t.Fatal("replayed generation dispatched")
		}
		if err := json.Unmarshal(request(token, "POST", prefix+"inspect", data, 200), &state); err != nil {
			t.Fatal(err)
		}
		data.Generation = state.Generation
		request(token, "POST", prefix+"save", data, 200)
		if err := target.QueryRow("SELECT note FROM " + table + " WHERE id=1").Scan(&note); err != nil || note != updated {
			t.Fatal("automatic save did not commit", err)
		}
		missingKey := prepare("SELECT id, note FROM "+table+" ORDER BY id", false)
		confirm(missingKey)
		partial := wait(missingKey, "succeeded").Result
		if len(partial.ResultSets) == 1 {
			partial = &partial.ResultSets[0]
		}
		if partial.Grid != nil {
			data.Page, data.Statement = partial.Grid.ID, partial.Grid.Statement
			for i := 0; i < 2; i++ {
				var capability dbworkspace.GridState
				if err := json.Unmarshal(request(token, "POST", path(missingKey)+"/grid/inspect", data, 200), &capability); err != nil || len(capability.Writable) != 0 {
					t.Fatal("partial key became editable on inspect", err)
				}
			}
		}
	})

	// Reuse the authenticated API fixture and independent real target for the
	// managed transaction lifecycle. No platform table is a SQL test target.
	begin := func() dbworkspace.Transaction {
		t.Helper()
		var item dbworkspace.Transaction
		if err := json.Unmarshal(request(token, "POST", base+"/transactions", nil, 201), &item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	txPath := func(item dbworkspace.Transaction) string {
		return fmt.Sprintf("/api/database-transactions/%d", item.ID)
	}
	txStatus := func(item dbworkspace.Transaction) dbworkspace.Transaction {
		t.Helper()
		var current dbworkspace.Transaction
		json.Unmarshal(request(token, "GET", txPath(item), nil, 200), &current)
		return current
	}
	runInTx := func(item dbworkspace.Transaction, statement string, needsConfirmation bool) dbworkspace.Execution {
		t.Helper()
		prepared := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"sql": strings.ReplaceAll(statement, "public.workspace_probe", probe), "transaction_id": item.ID}, 201))
		if prepared.RequiresConfirmation != needsConfirmation {
			t.Fatal("manual transaction changed the SQL confirmation classification")
		}
		confirm(prepared)
		return wait(prepared, "succeeded")
	}
	attach := func(item dbworkspace.Transaction) *websocket.Conn {
		t.Helper()
		channel, _, err := websocket.Dial(context.Background(), strings.Replace(server.URL, "http://", "ws://", 1)+txPath(item)+"/connection", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {sessionCookie + "=" + token}, "Origin": {server.URL}}})
		if err != nil {
			t.Fatal("transaction websocket failed", err)
		}
		channel.CloseRead(context.Background())
		return channel
	}
	t.Run("a replaced transaction socket invalidates its editable snapshot", func(t *testing.T) {
		tx := begin()
		first := attach(tx)
		defer first.CloseNow()
		executed := runInTx(tx, "SELECT id,value FROM public.workspace_probe WHERE id=1", false)
		part := executed.Result
		if len(part.ResultSets) == 1 {
			part = &part.ResultSets[0]
		}
		if part.Grid == nil {
			t.Fatal("missing transaction page")
		}
		data := dbworkspace.GridInput{Page: part.Grid.ID, Statement: part.Grid.Statement}
		prefix := path(executed) + "/grid/"
		var state dbworkspace.GridState
		if err := json.Unmarshal(request(token, "POST", prefix+"inspect", data, 200), &state); err != nil || len(state.Writable) != 1 {
			t.Fatal("missing writable page", err)
		}
		newer := attach(tx)
		defer newer.CloseNow()
		newValue := "stale-attachment"
		data.Changes = []dbworkspace.GridChange{{Row: 0, Cells: map[int]*string{1: &newValue}}}
		data.Generation = state.Generation
		request(token, "POST", prefix+"save", data, 409)
		current := txStatus(tx)
		request(token, "POST", txPath(tx)+"/rollback", map[string]any{"confirmed": true, "revision": current.Revision}, 200)
	})

	var plan dbworkspace.SQLPlan
	json.Unmarshal(request(token, "POST", base+"/sql-plan", map[string]any{"sql": "BEGIN; SELECT 1; COMMIT; SELECT 2"}, 200), &plan)
	if !plan.HasControls || len(plan.Steps) != 4 || plan.Steps[2].Kind != "commit" {
		t.Fatal("SQL controls were not planned in order")
	}
	manual := begin()
	channel := attach(manual)
	// BEGIN in an existing managed transaction is a PostgreSQL notice, not a
	// hard failure or a replacement connection. END must use confirmed API.
	begun := runInTx(manual, "BEGIN", false)
	if begun.Result.CommandTag != "BEGIN" || txStatus(manual).ID != manual.ID {
		t.Fatal("nested BEGIN replaced the transaction or became an error")
	}
	request(token, "POST", base+"/executions", map[string]any{"sql": "COMMIT", "transaction_id": manual.ID}, 400)
	request(otherToken, "GET", txPath(manual), nil, 404)
	request(login(operator.Username, password), "GET", txPath(manual), nil, 404)
	runInTx(manual, "SELECT value FROM public.workspace_probe WHERE id=1", false)
	runInTx(manual, "UPDATE public.workspace_probe SET value='manual' WHERE id=1; SELECT value FROM public.workspace_probe", false)
	beforeRejection := txStatus(manual)
	rejectNativeReturning("UPDATE public.workspace_probe SET value='blocked-returning' WHERE id=1 RETURNING id", manual.ID)
	if after := txStatus(manual); after.Revision != beforeRejection.Revision || after.UpdatedRows != beforeRejection.UpdatedRows || after.State != "active" {
		t.Fatal("rejected native RETURNING changed the original transaction")
	}
	preserved := runInTx(manual, "SELECT value FROM public.workspace_probe WHERE id=1", false)
	if preserved.Result == nil || len(preserved.Result.Rows) != 1 || len(preserved.Result.Rows[0]) != 1 || preserved.Result.Rows[0][0] == nil || *preserved.Result.Rows[0][0] != "manual" {
		t.Fatal("rejected native RETURNING changed prior uncommitted data")
	}
	runInTx(manual, "UPDATE public.workspace_probe SET value='manual-again' WHERE id=1", false)
	current := txStatus(manual)
	if current.UpdatedRows != "2" || !current.AffectedKnown || current.State != "active" {
		t.Fatal("manual DML total included SELECT or lost repeated updates")
	}
	var outside string
	target.QueryRow("SELECT value FROM " + probe + " WHERE id=1").Scan(&outside)
	if outside != "private-row-literal" {
		t.Fatal("manual write committed before explicit confirmation")
	}
	request(token, "POST", txPath(manual)+"/commit", map[string]any{"confirmed": false, "revision": current.Revision}, 400)
	request(token, "POST", txPath(manual)+"/commit", map[string]any{"confirmed": true, "revision": manual.Revision}, 409)
	request(token, "POST", txPath(manual)+"/commit", map[string]any{"confirmed": true, "revision": current.Revision}, 200)
	channel.CloseNow()
	target.QueryRow("SELECT value FROM " + probe + " WHERE id=1").Scan(&outside)
	if outside != "manual-again" || txStatus(manual).Outcome != "committed" {
		t.Fatal("commit did not become externally visible")
	}
	resumed := begin()
	channel = attach(resumed)
	runInTx(resumed, "INSERT INTO public.workspace_probe VALUES(8,'uncommitted')", false)
	channel.Close(websocket.StatusNormalClosure, "simulate browser disconnect")
	channel = attach(resumed)
	visible := runInTx(resumed, "SELECT id FROM public.workspace_probe WHERE id=8", false)
	if len(visible.Result.Rows) != 1 || txStatus(resumed).ID != resumed.ID {
		t.Fatal("short disconnect replaced the physical transaction")
	}
	current = txStatus(resumed)
	request(token, "POST", txPath(resumed)+"/rollback", map[string]any{"confirmed": true, "revision": current.Revision}, 200)
	channel.CloseNow()
	target.QueryRow("SELECT count(*) FROM " + probe + " WHERE id=8").Scan(&count)
	if count != 0 || txStatus(resumed).UpdatedRows != "0" {
		t.Fatal("rollback retained writes or counted rolled-back DML")
	}
	aborted := begin()
	channel = attach(aborted)
	for _, check := range []struct {
		sql, code string
	}{{"SELECT 1/0", "22012"}, {"SELECT 1", "25P02"}} {
		prepared := decodeDatabaseExecution(t, request(token, "POST", base+"/executions", map[string]any{"sql": check.sql, "transaction_id": aborted.ID}, 201))
		confirm(prepared)
		failed := wait(prepared, "unknown")
		if failed.Result.ErrorCode != check.code {
			t.Fatal("aborted transaction lost PostgreSQL diagnostic", failed.Result.ErrorCode)
		}
	}
	current = txStatus(aborted)
	request(token, "POST", txPath(aborted)+"/rollback", map[string]any{"confirmed": true, "revision": current.Revision}, 200)
	channel.CloseNow()
	revokedRunning := prepare("SELECT pg_sleep(10)", false)
	confirm(revokedRunning)
	time.Sleep(150 * time.Millisecond)
	grants(false)
	time.Sleep(2300 * time.Millisecond)
	grants(true)
	wait(revokedRunning, "unknown")
	secondSession := login(operator.Username, password)
	boundSession := prepare("SELECT 1", false)
	request(secondSession, "POST", path(boundSession)+"/confirm", map[string]string{"digest": boundSession.Digest}, 409)
	timedOutConfirmation := prepare("SELECT 1", false)
	if _, err := db.Exec("UPDATE database_executions SET expires_at=now()-interval '1 second' WHERE id=$1", timedOutConfirmation.ID); err != nil {
		t.Fatal(err)
	}
	request(token, "POST", path(timedOutConfirmation)+"/confirm", map[string]string{"digest": timedOutConfirmation.Digest}, 409)

	malformed := prepare("SELECT 'private-literal' FROM nonexistent_test_relation", false)
	confirm(malformed)
	got = wait(malformed, "unknown")
	if got.Result.ErrorCode == "" || strings.Contains(got.Result.Message, "private-literal") {
		t.Fatal("unsafe or missing database error diagnostics")
	}
	leaseStart := time.Now()
	expiring := begin()
	runInTx(expiring, "INSERT INTO public.workspace_probe VALUES(9,'lease-expiry')", false)
	deadline := time.Now().Add(dbworkspace.TransactionReconnectGrace + 8*time.Second)
	// Exercise automatic statement timeout while the separate uncommitted
	// manual transaction is within its original, unrenewed lease.
	timeoutStart := time.Now()
	timeout := prepare("SELECT pg_sleep(35)", false)
	confirm(timeout)
	wait(timeout, "unknown")
	if time.Since(timeoutStart) < 29*time.Second {
		t.Fatal("statement did not run to the default timeout")
	}
	for time.Now().Before(deadline) && txStatus(expiring).State != "expired" {
		time.Sleep(time.Second)
	}
	if time.Since(leaseStart) < dbworkspace.TransactionReconnectGrace-time.Second {
		t.Fatal("manual transaction expired before its default lease")
	}
	if current = txStatus(expiring); current.State != "expired" || current.Outcome != "rolled_back" {
		t.Fatal("one-minute browser lease did not roll back and expire the transaction", current.State, current.Outcome)
	}
	if err := target.QueryRow("SELECT count(*) FROM " + probe + " WHERE id=9").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("expired transaction left committed test data")
	}
	var leaked bool
	db.QueryRow("SELECT EXISTS(SELECT 1 FROM audit_logs WHERE detail::text LIKE '%private-row-literal%' OR detail::text LIKE '%must-not-run%')").Scan(&leaked)
	if leaked {
		t.Fatal("SQL literal leaked to audit")
	}
	var credentialBytes []byte
	db.QueryRow("SELECT ciphertext FROM database_credentials LIMIT 1").Scan(&credentialBytes)
	if len(credentialBytes) == 0 || cfg.Password != "" && bytes.Contains(credentialBytes, []byte(cfg.Password)) {
		t.Fatal("credential not encrypted")
	}
	assertSchemaUpToDate(t, db)
	request(adminToken, "DELETE", base, nil, 204)
	request(token, "GET", base+"/metadata", nil, 403)
	if string(request(adminToken, "GET", "/api/databases", nil, 200)) != "[]" {
		t.Fatal("archived connection listed")
	}
	// Identities and audit tables are isolated from the direct target.
	var targetHasPlatformTables bool
	target.QueryRow("SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_name='database_executions')").Scan(&targetHasPlatformTables)
	if targetHasPlatformTables {
		t.Fatal("test databases were not isolated")
	}
}
