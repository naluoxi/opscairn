package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestJDBCConnectionInstallBindingAndClosedAdmission(t *testing.T) {
	if os.Getenv("OPSCAIRN_JDBC_CT161_INSTALL") != "1" {
		t.Skip("explicit dedicated CT161 JDBC API/download test not selected")
	}
	db := terminalTestDB(t)
	ids, _ := idgen.New(987)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, password, err := audit.CreateUserWithRole(context.Background(), "jdbc-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, err := audit.Authenticate(context.Background(), admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	operator, password, err := audit.CreateUser(context.Background(), "jdbc-user")
	if err != nil {
		t.Fatal(err)
	}
	_, userToken, err := audit.Authenticate(context.Background(), operator.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	drivers, err := jdbcworker.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := dbworkspace.New(db, ids, vault, access, audit).WithJDBCDrivers(drivers)
	t.Cleanup(service.CloseTransactions)
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithDatabase(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	request := func(token, method, path string, input any, expected int) []byte {
		t.Helper()
		body, _ := json.Marshal(input)
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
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
	release := "postgresql-42.7.14"
	install := "/api/database-drivers/" + release + "/install"
	request("", "GET", "/api/database-drivers", nil, 401)
	request(userToken, "GET", "/api/database-drivers", nil, 403)
	request(userToken, "POST", install, nil, 403)
	var denied int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='authz.denied' AND detail->>'change_kind'='database_driver'`).Scan(&denied); err != nil || denied != 1 {
		t.Fatal("driver administration denial was not audited", err)
	}
	if _, err := drivers.Available(release); err == nil {
		t.Fatal("unauthorized request installed a driver")
	}
	request(adminToken, "POST", "/api/database-drivers/unmaintained/install", nil, 400)
	input := map[string]any{
		"name": "jdbc-api-bound", "engine": "postgres", "address": "127.0.0.1", "port": 55433,
		"database": "jdbc_not_opened", "username": "jdbc_not_opened", "password": "test-only-not-a-live-credential", "tls_mode": "disable", "jdbc_driver_id": release,
	}
	request(adminToken, "POST", "/api/databases", input, 400)
	if _, err := db.Exec(`CREATE FUNCTION reject_jdbc_install_audit() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN IF NEW.action='database.driver.install' THEN RAISE EXCEPTION 'test audit unavailable'; END IF; RETURN NEW; END $$;
        CREATE TRIGGER reject_jdbc_install_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_jdbc_install_audit()`); err != nil {
		t.Fatal(err)
	}
	request(adminToken, "POST", install, nil, 503)
	if _, err := drivers.Available(release); err == nil {
		t.Fatal("audit failure did not prevent installation")
	}
	if _, err := db.Exec("DROP TRIGGER reject_jdbc_install_audit ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	request(adminToken, "POST", install, nil, 204)
	request(adminToken, "POST", install, nil, 204)
	if _, err := drivers.Available(release); err != nil {
		t.Fatal("verified installation unavailable", err)
	}
	var catalog []dbworkspace.JDBCDriver
	if json.Unmarshal(request(adminToken, "GET", "/api/database-drivers", nil, 200), &catalog) != nil {
		t.Fatal("invalid catalog")
	}
	installed := false
	for _, driver := range catalog {
		if driver.ID == release {
			installed = driver.Status == "installed" && driver.CanDownload && !driver.Executable
		}
	}
	if !installed {
		t.Fatal("catalog claims an executable or missing driver")
	}
	request(adminToken, "POST", "/api/databases", input, 200)
	var connections []struct {
		ID      string `json:"id"`
		Driver  string `json:"jdbc_driver_id"`
		Version string `json:"version"`
	}
	if json.Unmarshal(request(adminToken, "GET", "/api/databases", nil, 200), &connections) != nil || len(connections) != 1 || connections[0].Driver != release {
		t.Fatal("connection version not pinned")
	}
	base := "/api/databases/" + connections[0].ID
	for _, path := range []string{"/test", "/transactions", "/executions"} {
		response := request(adminToken, "POST", base+path, map[string]string{"sql": "SELECT 1"}, 503)
		if !bytes.Contains(response, []byte("jdbc_admission_unavailable")) {
			t.Fatal("closed admission used another driver")
		}
	}
	request(adminToken, "GET", base+"/metadata", nil, 503)
	delete(input, "jdbc_driver_id")
	delete(input, "password")
	input["name"] = "older-client-edit"
	request(adminToken, "PUT", base, input, 200)
	var driver string
	var revision int
	if err := db.QueryRow("SELECT jdbc_driver_id,version FROM database_connections WHERE id=$1", connections[0].ID).Scan(&driver, &revision); err != nil || driver != release || revision != 2 {
		t.Fatal("older client switched release or did not advance revision")
	}
	input["jdbc_driver_id"] = "oracle-23.26.3.0.0"
	request(adminToken, "PUT", base, input, 400)
	var requested, succeeded int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE detail->>'outcome'='requested'), count(*) FILTER (WHERE detail->>'outcome'='succeeded') FROM audit_logs WHERE action='database.driver.install'`).Scan(&requested, &succeeded); err != nil || requested != 2 || succeeded != 2 {
		t.Fatal("installation audit missing", err)
	}
	if err := audit.RevokeSession(context.Background(), adminToken); err != nil {
		t.Fatal(err)
	}
	request(adminToken, "POST", install, nil, 401)
	t.Log(fmt.Sprintf("real maintained package install/offline reuse; role/session checks, persisted release+revision, old-client preservation and all JDBC gates passed (%s)", release))
}
