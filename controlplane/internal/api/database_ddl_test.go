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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// The opt-in fixture supplies already-created objects in disposable loopback
// targets. The API, management database, credentials, and drivers are real;
// this test never writes to the target or changes its database privileges.
func TestDatabaseObjectDDL(t *testing.T) {
	root := os.Getenv("OPSCAIRN_TEST_DDL_FIXTURES")
	if root == "" {
		t.Skip("requires disposable DDL targets and installed JDBC fixtures")
	}
	data, err := os.ReadFile(filepath.Join(root, "targets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Input                                                                       dbworkspace.Input
		Schema, Table, View, ForbiddenSchema, Forbidden, Hidden, Large, Unsupported string
		TableFragments, ViewFragments                                               []string
		TableOrderedFragments, TableOmittedFragments                                []string
	}
	if err := json.Unmarshal(data, &fixtures); err != nil || len(fixtures) == 0 {
		t.Fatal("invalid fixture descriptions")
	}
	clear(data)
	db := terminalTestDB(t)
	ids, err := idgen.New(985)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	ctx := context.Background()
	login := func(name, role string) (*auth.User, string) {
		t.Helper()
		user, password, err := audit.CreateUserWithRole(ctx, name, role)
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := audit.Authenticate(ctx, user.Username, password)
		if err != nil {
			t.Fatal(err)
		}
		return user, token
	}
	_, adminToken := login("ddl-admin", "admin")
	operator, operatorToken := login("ddl-user", "user")
	driverStore, err := jdbcworker.NewStore(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	config, err := jdbcworker.InstalledConfig("java", filepath.Join(root, "jdbc-worker.jar"))
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jdbcworker.NewRuntime(driverStore, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Close)
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := dbworkspace.New(db, ids, vault, access, audit).
		WithGateway(gateway.New(db, access, audit, nil, nil)).WithJDBCDrivers(driverStore).WithJDBCRuntime(runtime)
	t.Cleanup(service.CloseTransactions)

	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithDatabase(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()

	for _, fixture := range fixtures {
		t.Run(fixture.Input.Name, func(t *testing.T) {
			if fixture.Input.Address != "127.0.0.1" || !fixture.Input.Gateway.Direct() || fixture.Input.Port <= 0 ||
				fixture.Input.Database != "ddl_target" && fixture.Input.Database != "fixture" && fixture.Input.Database != "FREEPDB1" {
				t.Fatal("the target must use the disposable direct fixture")
			}
			request := func(token, method, path string, input any, status int) []byte {
				t.Helper()
				payload, _ := json.Marshal(input)
				req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(payload))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != status {
					t.Fatalf("%s %s: got %d, want %d (body withheld)", method, path, resp.StatusCode, status)
				}
				return body
			}
			var saved struct{ ID idgen.ID }
			body := request(adminToken, "POST", "/api/databases", fixture.Input, 200)
			if err := json.Unmarshal(body, &saved); err != nil || saved.ID == 0 {
				t.Fatal("fixture connection not saved")
			}
			path := fmt.Sprintf("/api/databases/%d", saved.ID)
			meta := func(kind, schema, name string, status int) []byte {
				t.Helper()
				query := url.Values{"kind": {kind}, "schema": {schema}, "table": {name}}
				return request(operatorToken, "GET", path+"/metadata?"+query.Encode(), nil, status)
			}
			meta("ddl", fixture.Schema, fixture.Table, 403)
			grant := func(level authz.DatabaseAccess, status int) {
				t.Helper()
				request(adminToken, "PUT", path+"/grants", map[string]any{"grants": []authz.DatabaseGrant{{UserID: operator.ID, Access: level}}}, status)
			}
			if fixture.Input.Engine == "oracle" {
				grant(authz.DatabaseReadOnly, 400)
				grant(authz.DatabaseReadWrite, 204)
			} else {
				grant(authz.DatabaseReadOnly, 204)
			}
			check := func(name string, fragments []string) string {
				t.Helper()
				var result dbworkspace.Result
				if err := json.Unmarshal(meta("ddl", fixture.Schema, name, 200), &result); err != nil || result.Truncated ||
					len(result.Columns) != 1 || result.Columns[0] != "ddl" || len(result.Rows) != 1 ||
					len(result.Rows[0]) != 1 || result.Rows[0][0] == nil {
					t.Fatal("expected one complete DDL value")
				}
				for _, fragment := range fragments {
					if !strings.Contains(strings.ToUpper(*result.Rows[0][0]), strings.ToUpper(fragment)) {
						t.Fatalf("%s is missing %q", name, fragment)
					}
				}
				return *result.Rows[0][0]
			}
			definition := check(fixture.Table, fixture.TableFragments)
			for _, fragment := range fixture.TableOmittedFragments {
				if strings.Contains(definition, fragment) {
					t.Fatalf("%s unexpectedly contains %q", fixture.Table, fragment)
				}
			}
			for _, fragment := range fixture.TableOrderedFragments {
				_, tail, found := strings.Cut(definition, fragment)
				if !found {
					t.Fatalf("%s is missing %q in the expected order", fixture.Table, fragment)
				}
				definition = tail
			}
			check(fixture.View, fixture.ViewFragments)
			meta("ddl", fixture.Schema, "", 400)
			meta("ddl", fixture.ForbiddenSchema, fixture.Hidden, 422)
			if fixture.Forbidden != "" {
				var structure dbworkspace.Result
				if err := json.Unmarshal(meta("columns", fixture.ForbiddenSchema, fixture.Forbidden, 200), &structure); err != nil || len(structure.Rows) == 0 {
					t.Fatal("the separately granted object should remain available in the structure view")
				}
				denied := meta("ddl", fixture.ForbiddenSchema, fixture.Forbidden, 422)
				if !bytes.Contains(denied, []byte("database_ddl_unavailable")) {
					t.Fatal("expected explicit unavailable DDL")
				}
			}
			if fixture.Unsupported != "" {
				meta("ddl", fixture.Schema, fixture.Unsupported, 422)
			}
			if fixture.Large != "" {
				large := meta("ddl", fixture.Schema, fixture.Large, 422)
				if !bytes.Contains(large, []byte("database_ddl_too_large")) || bytes.Contains(large, []byte("CREATE TABLE")) {
					t.Fatal("truncated DDL must not be returned")
				}
			}
			request(adminToken, "PUT", path+"/grants", map[string]any{"grants": []authz.DatabaseGrant{}}, 204)
			meta("ddl", fixture.Schema, fixture.Table, 403)
		})
	}
}
