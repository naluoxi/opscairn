package dbworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// This verifies the Service result adapter against ordinary real Oracle SQL.
// It does not open product admission, test gateway boundaries or claim that
// actor/approval/lease orchestration has migrated to JDBC.
func TestOracleJDBCServiceResultAdapter(t *testing.T) {
	if os.Getenv("OPSCAIRN_JDBC_CT161") != "1" {
		t.Skip("dedicated CT161 JDBC result adapter not selected")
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
	runtime, err := jdbcworker.NewRuntime(store, jdbcworker.Config{Java: "/opt/oracle/product/26ai/dbhomeFree/jdk/bin/java", WorkerJar: jdbcworker.Artifact{Path: jar, SHA256: hex.EncodeToString(sum[:])}})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	private, err := os.ReadFile("/var/lib/opscairn-oracle-test/test-private.json")
	if err != nil {
		t.Fatal("designated credentials unavailable")
	}
	var credentials struct{ Username, Password, Database string }
	err = json.Unmarshal(private, &credentials)
	clear(private)
	if err != nil || credentials.Username != "OPSC_TEST" || credentials.Database != "FREEPDB1" {
		t.Fatal("designated target mismatch")
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	session, err := runtime.Open(ctx, "oracle-23.26.3.0.0", jdbcworker.OpenOptions{Engine: "oracle", Host: "127.0.0.1", Port: 1521, Database: credentials.Database, Username: credentials.Username, Password: credentials.Password})
	credentials.Password = ""
	if err != nil {
		t.Fatal("Oracle open failed", err)
	}
	defer session.Close(context.Background())
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	run := func(statement string) (Result, error) {
		t.Helper()
		parts, err := oracleStatements(statement)
		if err != nil || len(parts) != 1 {
			t.Fatal("statement parsing failed")
		}
		return oracleJDBCResult(ctx, session, parts[0], &budget)
	}
	name := fmt.Sprintf("JDBC_S_%d", time.Now().UnixNano()%1000000000000)
	if _, err := run("CREATE TABLE " + name + " (ID NUMBER,C CLOB,B BLOB)"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := session.Execute(cleanup, "DROP TABLE "+name+" PURGE", nil, jdbcworker.Limits{}); err != nil {
			t.Error("owned result-adapter table cleanup failed")
		}
	}()
	if _, err := run("INSERT INTO " + name + " VALUES (1,EMPTY_CLOB(),EMPTY_BLOB())"); err != nil {
		t.Fatal(err)
	}
	result, err := run("SELECT CAST(NULL AS VARCHAR2(1)) N,C,B,HEXTORAW('00FF') R FROM " + name)
	if err != nil || len(result.Rows) != 1 || len(result.Rows[0]) != 4 || result.Rows[0][0] != nil || result.Rows[0][1] == nil || result.Rows[0][2] == nil || result.Rows[0][3] == nil || *result.Rows[0][1] != "" || *result.Rows[0][2] != "base64:" || *result.Rows[0][3] != "base64:AP8=" {
		t.Fatal("Service result null/empty/binary conversion failed", err)
	}
	if result.TransactionState != "" || result.StatementCount != 1 || result.ElapsedMS < 0 || result.StartedAt == "" || result.FinishedAt == "" {
		t.Fatal("result timings or transaction claims changed")
	}
	large := []byte(strings.Repeat("x", 3*1024*1024))
	for _, column := range []struct {
		name string
		kind byte
	}{{"C", jdbcworker.LongText}, {"B", jdbcworker.LongBinary}} {
		if _, err := session.Execute(ctx, "UPDATE "+name+" SET "+column.name+"=? WHERE ID=1", []jdbcworker.Parameter{{Kind: column.kind, Data: large}}, jdbcworker.Limits{}); err != nil {
			t.Fatal("large test value preparation failed", err)
		}
	}
	budget = resultBudget{rows: MaxRows, bytes: MaxBytes}
	result, err = run("SELECT C,B FROM " + name)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] == nil || result.Rows[0][1] == nil || !result.Truncated || len(*result.Rows[0][0]) != MaxCellBytes || len(*result.Rows[0][1]) > MaxCellBytes {
		t.Fatal("Service encoded cell limits failed", err)
	}
	budget = resultBudget{rows: MaxRows, bytes: MaxBytes}
	result, err = run("SELECT JDBC_MISSING_COLUMN FROM " + name)
	if err == nil || result.ErrorCode != "ORA-00904" || result.ErrorSeverity != "ERROR" {
		t.Fatal("native Oracle diagnostics lost in Service conversion")
	}
	result, err = run("SELECT 314 FROM SYS.DUAL")
	if err != nil || len(result.Rows) != 1 || *result.Rows[0][0] != "314" {
		t.Fatal("fixed connection could not continue after native error")
	}
}
