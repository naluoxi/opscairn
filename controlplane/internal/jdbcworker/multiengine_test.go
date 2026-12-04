package jdbcworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestInstallLockedMultiEngineDrivers(t *testing.T) {
	if os.Getenv("OPSCAIRN_JDBC_CT161_INSTALL") != "1" {
		t.Skip("explicit dedicated CT161 driver installation not selected")
	}
	store, err := NewStore("/var/lib/opscairn-oracle-test/jdbc-stage1/data")
	if err != nil {
		t.Fatal(err)
	}
	for _, release := range Catalog() {
		if _, err := store.Install(context.Background(), release.ID); err != nil {
			t.Fatalf("install %s: %v", release.ID, err)
		}
	}
}

func multiEngineProcess(t *testing.T) *Process {
	t.Helper()
	if os.Getenv("OPSCAIRN_JDBC_CT161") != "1" {
		t.Skip("dedicated CT161 JDBC integration not selected")
	}
	root := "/var/lib/opscairn-oracle-test/jdbc-stage1"
	store, err := NewStore(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	jar := filepath.Join(root, "opscairn-jdbc-worker.jar")
	payload, err := os.ReadFile(jar)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	p, err := Start(context.Background(), Config{
		Java: "/opt/oracle/product/26ai/dbhomeFree/jdk/bin/java", WorkerJar: Artifact{jar, hex.EncodeToString(sum[:])},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	for _, release := range Catalog() {
		files, err := store.Available(release.ID)
		if err != nil {
			t.Fatalf("explicitly install %s before regression: %v", release.ID, err)
		}
		if err := p.Load(context.Background(), release.ID, files); err != nil {
			t.Fatalf("load %s: %v", release.ID, err)
		}
	}
	return p
}

func testTarget(t *testing.T, engine, directory string, port int) OpenOptions {
	t.Helper()
	payload, err := os.ReadFile("/var/lib/opscairn-" + directory + "/test-private.json")
	if err != nil {
		t.Fatal("designated test credentials unavailable")
	}
	var c struct{ Username, Password, Database string }
	err = json.Unmarshal(payload, &c)
	clear(payload)
	if err != nil || c.Username == "" || c.Database == "" {
		t.Fatal("designated test target invalid")
	}
	tlsMode := "require"
	if engine == "oracle" {
		tlsMode = "disable"
	}
	return OpenOptions{engine, "127.0.0.1", port, c.Database, c.Username, c.Password, tlsMode}
}

// Ordinary SQL/transaction regression only. This does not exercise redirects,
// isolation, network boundaries, product authorization or gateway admission.
func TestMultiEngineJDBCSharedWorkerTransactions(t *testing.T) {
	p := multiEngineProcess(t)
	dsn, err := url.Parse(os.Getenv("OPSCAIRN_DATABASE_TEST_DSN"))
	if err != nil || dsn.Scheme != "postgres" && dsn.Scheme != "postgresql" || dsn.Hostname() != "127.0.0.1" || dsn.Port() != "55433" || dsn.User == nil {
		t.Fatal("designated regression PostgreSQL DSN required")
	}
	password, _ := dsn.User.Password()
	targets := []OpenOptions{
		{"postgres", "127.0.0.1", 55433, strings.TrimPrefix(dsn.Path, "/"), dsn.User.Username(), password, "disable"},
		testTarget(t, "mysql", "mysql57-test", 3309),
		testTarget(t, "mysql", "mysql-test", 3308),
		testTarget(t, "mariadb", "multidb-test", 3307),
		testTarget(t, "oracle", "oracle-test", 1521),
	}
	for _, options := range targets {
		t.Run(options.Engine+"_"+strconv.Itoa(options.Port), func(t *testing.T) {
			ctx, stop := context.WithTimeout(context.Background(), 60*time.Second)
			defer stop()
			first, err := p.Open(ctx, options)
			if err != nil {
				t.Fatal("first open", err)
			}
			defer first.Close(context.Background())
			second, err := p.Open(ctx, options)
			if err != nil {
				t.Fatal("observer open", err)
			}
			defer second.Close(context.Background())
			identity := "SELECT CONNECTION_ID()"
			if options.Engine == "postgres" {
				identity = "SELECT pg_backend_pid()"
			} else if options.Engine == "oracle" {
				identity = "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL"
			}
			original := scalar(t, ctx, first, identity)
			if original == scalar(t, ctx, second, identity) {
				t.Fatal("physical connections are shared")
			}
			name := "JDBC_M_" + strconv.FormatInt(time.Now().UnixNano()%1000000000000, 10)
			execute(t, ctx, first, "CREATE TABLE "+name+" (ID INTEGER PRIMARY KEY,V INTEGER)")
			defer execute(t, context.Background(), second, "DROP TABLE "+name)
			execute(t, ctx, first, "INSERT INTO "+name+" VALUES (1,10)")
			if _, err := first.Begin(ctx); err != nil {
				t.Fatal("begin", err)
			}
			execute(t, ctx, first, "UPDATE "+name+" SET V=20 WHERE ID=1")
			if scalar(t, ctx, second, "SELECT V FROM "+name) != "10" {
				t.Fatal("uncommitted write visible")
			}
			if options.Engine != "postgres" {
				execute(t, ctx, first, "ALTER TABLE "+name+" ADD EXTRA INTEGER")
				execute(t, ctx, first, "UPDATE "+name+" SET V=30 WHERE ID=1")
			}
			if _, err := first.Rollback(ctx); err != nil {
				t.Fatal("rollback", err)
			}
			want := "20"
			if options.Engine == "postgres" {
				want = "10"
			}
			if scalar(t, ctx, second, "SELECT V FROM "+name) != want {
				t.Fatal("native DDL/rollback effect changed")
			}
			if _, err := first.Begin(ctx); err != nil {
				t.Fatal(err)
			}
			execute(t, ctx, first, "UPDATE "+name+" SET V=? WHERE ID=1", Parameter{Kind: Integer, Integer: 40})
			if _, err := first.Commit(ctx); err != nil {
				t.Fatal("commit", err)
			}
			if scalar(t, ctx, second, "SELECT V FROM "+name) != "40" {
				t.Fatal("commit effect changed")
			}
			r, err := first.Execute(ctx, "SELECT JDBC_MISSING_COLUMN FROM "+name, nil, Limits{})
			if err == nil || !r.Known || r.Code != "jdbc_sql_error" || r.SQLState == "" && r.VendorCode == 0 {
				t.Fatal("native error diagnostic lost")
			}
			if scalar(t, ctx, first, identity) != original {
				t.Fatal("connection was replaced")
			}
		})
	}
}

func TestRuntimeLoadsNewEngineWithoutReplacingOriginalHandle(t *testing.T) {
	if os.Getenv("OPSCAIRN_JDBC_CT161") != "1" {
		t.Skip("dedicated CT161 JDBC integration not selected")
	}
	root := "/var/lib/opscairn-oracle-test/jdbc-stage1"
	store, err := NewStore(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	jar := filepath.Join(root, "opscairn-jdbc-worker.jar")
	data, err := os.ReadFile(jar)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	runtime, err := NewRuntime(store, Config{Java: "/opt/oracle/product/26ai/dbhomeFree/jdk/bin/java", WorkerJar: Artifact{jar, hex.EncodeToString(sum[:])}})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtime.idleTimeout = 150 * time.Millisecond
	ctx, stop := context.WithTimeout(context.Background(), 45*time.Second)
	defer stop()
	oracle := testTarget(t, "oracle", "oracle-test", 1521)
	first, err := runtime.Open(ctx, "oracle-23.26.3.0.0", oracle)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close(context.Background())
	original := scalar(t, ctx, first, "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL")
	if _, err := first.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	mysql := testTarget(t, "mysql", "mysql57-test", 3309)
	second, err := runtime.Open(ctx, "mysql-mariadb-3.5.11", mysql)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(context.Background())
	if first.worker != second.worker || len(first.worker.loaded) != 2 {
		t.Fatal("new engine spawned another JVM")
	}
	time.Sleep(3 * runtime.idleTimeout)
	if scalar(t, ctx, second, "SELECT 314") != "314" || scalar(t, ctx, first, "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL") != original {
		t.Fatal("dynamic loading changed original handle")
	}
	if _, err := first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Open(ctx, "oracle-23.26.3.0.0", mysql); err != ErrDriverMissing {
		t.Fatal("release accepted for another engine")
	}
	previous := first.worker
	previous.Close()
	if _, err := first.Execute(ctx, "SELECT 1 FROM SYS.DUAL", nil, Limits{}); err != ErrLost {
		t.Fatal("old connection did not remain lost")
	}
	// This new, explicit Open is not a replay of the failed old-handle call.
	third, err := runtime.Open(ctx, "oracle-23.26.3.0.0", oracle)
	if err != nil {
		t.Fatal(err)
	}
	if third.worker == previous || scalar(t, ctx, third, "SELECT 314 FROM SYS.DUAL") != "314" {
		t.Fatal("new explicit open did not use a new generation")
	}
	if _, err := first.Execute(ctx, "SELECT 1 FROM SYS.DUAL", nil, Limits{}); err != ErrLost {
		t.Fatal("old handle attached to a replacement process")
	}
	if err := third.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-third.worker.exited:
	case <-ctx.Done():
		t.Fatal("empty worker did not exit")
	}
	afterIdle, err := runtime.Open(ctx, "oracle-23.26.3.0.0", oracle)
	if err != nil {
		t.Fatal(err)
	}
	defer afterIdle.Close(context.Background())
	if afterIdle.worker == third.worker || scalar(t, ctx, afterIdle, "SELECT 314 FROM SYS.DUAL") != "314" {
		t.Fatal("explicit open after idle retirement did not use a fresh worker")
	}
}
