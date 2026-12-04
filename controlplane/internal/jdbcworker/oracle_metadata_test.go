package jdbcworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Component proof of the native transaction used by fixed Oracle metadata.
// Product authorization and SSH are covered separately by the real API run.
func TestOracleMetadataReadOnlyTransaction(t *testing.T) {
	root := os.Getenv("OPSCAIRN_ORACLE_METADATA_ACCEPTANCE_DIR")
	if root == "" {
		t.Skip("requires an explicit isolated Oracle metadata fixture")
	}
	if !filepath.IsAbs(root) || !strings.Contains(root, "/work/dev/jdbc-oracle-metadata-") {
		t.Fatal("dedicated metadata fixture required")
	}
	payload, err := os.ReadFile(filepath.Join(root, "private.json"))
	if err != nil {
		t.Fatal("isolated fixture credentials unavailable")
	}
	var private struct {
		Password string `json:"oracle_password"`
	}
	err = json.Unmarshal(payload, &private)
	clear(payload)
	if err != nil || private.Password == "" {
		t.Fatal("isolated fixture credentials invalid")
	}
	config, err := InstalledConfig(filepath.Join(root, "java-trusted"), filepath.Join(root, "worker.jar"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	worker, err := Start(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	store, err := NewStore(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := store.Available("oracle-23.26.3.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Load(ctx, "oracle-23.26.3.0.0", files); err != nil {
		t.Fatal(err)
	}
	session, err := worker.Open(ctx, OpenOptions{Engine: "oracle", Host: "172.29.156.6", Port: 2484, Database: "FREEPDB1", Username: "jdbc_user", Password: private.Password, TLSMode: "verify-full"})
	private.Password = ""
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if _, err := session.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Execute(ctx, "SET TRANSACTION READ ONLY", nil, Limits{}); err != nil {
		t.Fatal(err)
	}
	_, err = session.Execute(ctx, "UPDATE META_ITEMS SET VALUE='metadata-readonly-should-not-write' WHERE ID=1", nil, Limits{})
	var native *Failure
	if !errors.As(err, &native) || !native.Result.Known || native.Result.Code != "jdbc_sql_error" || native.Result.VendorCode != 1456 {
		t.Fatal("native Oracle READ ONLY did not refuse DML", err)
	}
	rolledBack, err := session.Rollback(ctx)
	if err != nil || !rolledBack.Known || rolledBack.Manual {
		t.Fatal("read-only transaction cleanup unconfirmed", err)
	}
	result, err := session.Execute(ctx, "SELECT VALUE FROM META_ITEMS WHERE ID=1", nil, Limits{})
	if err != nil || len(result.Rows) != 1 || len(result.Rows[0]) != 1 || string(result.Rows[0][0].Data) != "alpha" {
		t.Fatal("read-only metadata transaction changed fixture data", err)
	}
	t.Log("PASS native Oracle READ ONLY rejects DML with ORA-01456; rollback acknowledged and data unchanged")
}
