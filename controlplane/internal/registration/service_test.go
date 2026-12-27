package registration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func TestValidatePreview(t *testing.T) {
	const prefix = `{"name":"ssh","host_id":"1","address":"localhost","port":22,`
	for _, bad := range []string{
		`"Credential_id":"1"`, `"credential_id":"1","credential_id":"2"`, `"credential_id":1`, `"credential_id":"1","password":"secret"`,
		`"username":"a","credential_id":"1"`, `"username":"a","private_key":"secret"`, `"username":"a","passphrase":"secret"`, `"username":"user:secret"`,
		`"username":"a","gateway":{}`, `"username":"a","gateway":{"agent_host_id":"2","ssh_connection_id":"3"}`,
		`"username":"a","address":"ssh://user:secret@example.com"`,
	} {
		if Validate(aitools.Call{Name: aitools.AssetAddSSHConnectionTool, Arguments: []byte(prefix + bad + "}")}) == nil {
			t.Errorf("invalid preview accepted: %s", bad)
		}
	}
	call := aitools.Call{Name: aitools.AssetAddSSHConnectionTool, Arguments: []byte(prefix + `"username":"a"}`)}
	if Validate(call) != nil {
		t.Fatal("password prompt unavailable")
	}
	if _, err := decode(call, false); err == nil {
		t.Fatal("execution accepted omitted password")
	}
}

type fixture struct {
	*Service
	actor *auth.User
	grant Access
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid PostgreSQL test configuration")
	}
	server := stdlib.OpenDB(*config)
	t.Cleanup(func() { server.Close() })
	schema := "registration_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err = server.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Exec("DROP SCHEMA " + schema + " CASCADE") })
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	source, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(source)); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(234)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(t.Context(), "registration-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(db, audit, ids)
	hosts := inventory.NewStore(db, ids).WithManagement(access, audit)
	sshService := sshaccess.NewService(db, ids, vault, access, audit)
	gw := gateway.New(db, access, audit, nil, sshService.GatewayClient)
	databases := dbworkspace.New(db, ids, vault, access, audit).WithGateway(gw)
	return &fixture{Service: New(db, access, hosts, sshService.WithGateway(gw), databases), actor: admin,
		grant: Access{Check: context.Context.Err, CheckTx: func(ctx context.Context, tx *sql.Tx) error { return ctx.Err() }}}
}

func call(t *testing.T, name string, args fields) aitools.Call {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return aitools.Call{Name: name, Arguments: raw}
}

func (f *fixture) run(t *testing.T, name string, args fields) fields {
	t.Helper()
	out, err := f.Execute(t.Context(), f.actor, call(t, name, args), f.grant)
	if err != nil || out.Failed {
		t.Fatalf("%s failed: %v", name, err)
	}
	var data fields
	if json.Unmarshal(out.Data, &data) != nil {
		t.Fatal("malformed receipt")
	}
	return data
}

func TestCredentialPages(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 26; i++ {
		_, err := f.ssh.CreateCredential(t.Context(), f.actor, sshaccess.CredentialInput{Name: "asset", Username: strconv.Itoa(i), Kind: "ssh_password", Password: "fake"})
		if err != nil {
			t.Fatal(err)
		}
	}
	first := f.run(t, aitools.CredentialListTool, fields{})
	if len(first["credentials"].([]any)) != 25 || first["next_offset"] != float64(25) {
		t.Fatal("missing continuation")
	}
	last := f.run(t, aitools.CredentialListTool, fields{"offset": first["next_offset"]})
	page := last["credentials"].([]any)
	if len(page) != 1 || last["next_offset"] != nil || page[0].(fields)["username"] != "0" {
		t.Fatal("incorrect final credential page")
	}
	for _, invalid := range []any{nil, -1, "1", 0.1, 2147483648} {
		if Validate(call(t, aitools.CredentialListTool, fields{"offset": invalid})) == nil {
			t.Fatal("accepted invalid offset")
		}
	}
}

func TestRegistrationAuthorization(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	create := call(t, aitools.AssetCreateTool, fields{"name": "one", "address": "192.0.2.1"})
	revoked := f.grant
	revoked.CheckTx = func(context.Context, *sql.Tx) error { return authz.ErrDenied }
	if _, err := f.Execute(ctx, f.actor, create, revoked); !errors.Is(err, aitools.ErrContextRevoked) {
		t.Fatal("accepted revoked transaction grant", err)
	}
	out, err := f.Execute(ctx, f.actor, create, f.grant)
	if err != nil || out.Failed || len(out.Refs) != 1 {
		t.Fatal("host create", err)
	}
	out, err = f.Execute(ctx, f.actor, create, f.grant)
	if err != nil || !out.Failed || !bytes.Contains(out.Data, []byte("already_exists")) {
		t.Fatal("duplicate not detected")
	}
	restricted := f.grant
	restricted.AllowsHost = func(idgen.ID) bool { return false }
	for _, args := range []fields{
		{"name": "admin", "host_id": "1", "username": "admin", "password": "a", "port": 22, "address": "192.0.2.1"},
		{"name": "db", "engine": "postgres", "database": "db", "username": "a", "password": "a", "port": 5432, "tls_mode": "require", "address": "127.0.0.1", "gateway": fields{"agent_host_id": "1"}},
	} {
		tool := aitools.AssetAddSSHConnectionTool
		if args["engine"] != nil {
			tool = aitools.DatabaseCreateConnectionTool
		}
		if _, err := f.Execute(ctx, f.actor, call(t, tool, args), restricted); !errors.Is(err, aitools.ErrContextRevoked) {
			t.Fatal("accepted restricted grant", err)
		}
	}
	if _, err = f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	for _, def := range aitools.RegistrationDefinitions() {
		if _, err := f.Execute(ctx, f.actor, call(t, def.Name, fields{}), f.grant); !errors.Is(err, aitools.ErrContextRevoked) {
			t.Fatal("accepted disabled admin", def.Name, err)
		}
	}
}

func TestRegisterPostgres(t *testing.T) {
	dsn := os.Getenv("OPSCAIRN_DATABASE_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated workspace PostgreSQL")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Password == "" {
		t.Fatal("invalid workspace configuration")
	}
	f := newFixture(t)
	ctx := t.Context()
	args := fields{"name": "database", "address": config.Host, "port": config.Port, "engine": "postgres", "tls_mode": "require", "database": config.Database, "username": config.User, "password": config.Password}
	items := f.run(t, aitools.DatabaseListDriversTool, fields{"engine": "postgres"})["drivers"].([]any)
	if len(items) < 2 {
		t.Fatal("native and catalog drivers required")
	}
	for _, driver := range []string{"missing", "https://invalid.example/driver.jar"} {
		args["jdbc_driver_id"] = driver
		out, err := f.Execute(ctx, f.actor, call(t, aitools.DatabaseCreateConnectionTool, args), f.grant)
		if err == nil && !out.Failed {
			t.Fatal("accepted unknown driver")
		}
	}
	delete(args, "jdbc_driver_id")
	data := f.run(t, aitools.DatabaseCreateConnectionTool, args)
	if data["database_id"] == nil || data["jdbc_driver_id"] != "builtin" || data["test_status"] != "passed" {
		t.Fatal("PostgreSQL registration or TLS test failed")
	}
	args["name"] = "bad-auth"
	args["username"] = "unknown-test-user"
	args["password"] = "deliberately-incorrect"
	data = f.run(t, aitools.DatabaseCreateConnectionTool, args)
	if data["status"] != "created" || data["test_status"] != "failed" {
		t.Fatal("failed verification must not imply failed save")
	}
}
