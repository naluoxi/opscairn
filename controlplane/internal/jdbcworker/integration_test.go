package jdbcworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func integrationProcess(t *testing.T) (*Process, OpenOptions) {
	t.Helper()
	if os.Getenv("OPSCAIRN_JDBC_CT161") != "1" {
		t.Skip("dedicated CT161 JDBC integration not selected")
	}
	payload, err := os.ReadFile("/var/lib/opscairn-oracle-test/test-private.json")
	if err != nil {
		t.Fatal("designated test credentials unavailable")
	}
	var c struct{ Username, Password, Database string }
	err = json.Unmarshal(payload, &c)
	clear(payload)
	if err != nil || c.Username != "OPSC_TEST" || c.Database != "FREEPDB1" {
		t.Fatal("designated test target mismatch")
	}
	root := "/var/lib/opscairn-oracle-test/jdbc-stage1"
	jar := filepath.Join(root, "opscairn-jdbc-worker.jar")
	data, err := os.ReadFile(jar)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	p, err := Start(context.Background(), Config{
		Java:      "/opt/oracle/product/26ai/dbhomeFree/jdk/bin/java",
		WorkerJar: Artifact{jar, hex.EncodeToString(sum[:])},
	})
	if err != nil {
		t.Fatal("worker startup", err)
	}
	t.Cleanup(p.Close)
	if err := p.Load(context.Background(), "oracle-23.26.3.0.0", driverFiles(t, root)); err != nil {
		t.Fatal("load Oracle", err)
	}
	return p, OpenOptions{Engine: "oracle", Host: "127.0.0.1", Port: 1521, Database: c.Database, Username: c.Username, Password: c.Password}
}

func scalar(t *testing.T, ctx context.Context, s *Session, sql string) string {
	t.Helper()
	r, err := s.Execute(ctx, sql, nil, Limits{})
	if err != nil || len(r.Rows) != 1 || len(r.Rows[0]) != 1 || r.Rows[0][0].Kind != Text {
		t.Fatalf("scalar failed: %s / %v", r.Code, err)
	}
	return string(r.Rows[0][0].Data)
}

func execute(t *testing.T, ctx context.Context, s *Session, sql string, parameters ...Parameter) Result {
	t.Helper()
	r, err := s.Execute(ctx, sql, parameters, Limits{})
	if err != nil {
		t.Fatalf("statement failed: %s vendor=%d", r.Code, r.VendorCode)
	}
	return r
}

func TestOracleWorkerPinnedTransactionsAndStreams(t *testing.T) {
	p, options := integrationProcess(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	first, err := p.Open(ctx, options)
	if err != nil {
		t.Fatal("first open", err)
	}
	second, err := p.Open(ctx, options)
	if err != nil {
		t.Fatal("second open", err)
	}
	defer first.Close(context.Background())
	defer second.Close(context.Background())
	if first.handle == second.handle {
		t.Fatal("connections share a handle")
	}
	original := scalar(t, ctx, first, "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL")
	other := scalar(t, ctx, second, "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL")
	if original == other {
		t.Fatal("connections share physical SID")
	}
	prefix := fmt.Sprintf("JDBC_W_%d", time.Now().UnixNano()%1000000000000)
	tables := []string{prefix + "_T", prefix + "_B", prefix + "_L", prefix + "_R"}
	created := []string{}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		for _, name := range created {
			r, e := second.Execute(clean, "DROP TABLE "+name+" PURGE", nil, Limits{})
			if e != nil {
				t.Errorf("cleanup failed %s code=%s", name, r.Code)
			}
		}
	}()
	for i, columns := range []string{"ID NUMBER PRIMARY KEY,V NUMBER", "ID NUMBER,C CLOB,B BLOB", "ID NUMBER,V LONG", "ID NUMBER,V LONG RAW"} {
		execute(t, ctx, first, "CREATE TABLE "+tables[i]+" ("+columns+")")
		created = append(created, tables[i])
	}
	execute(t, ctx, first, "INSERT INTO "+tables[0]+" VALUES(1,10)")
	if _, err = first.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	execute(t, ctx, first, "UPDATE "+tables[0]+" SET V=20 WHERE ID=1")
	if scalar(t, ctx, second, "SELECT V FROM "+tables[0]+" WHERE ID=1") != "10" {
		t.Fatal("uncommitted write escaped")
	}
	native, e := first.Execute(ctx, "SELECT MISSING_COLUMN FROM SYS.DUAL", nil, Limits{})
	if e == nil || native.VendorCode != 904 || !native.Known {
		t.Fatal("native ORA-00904 lost")
	}
	if scalar(t, ctx, first, "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL") != original {
		t.Fatal("connection changed after error")
	}
	execute(t, ctx, first, "ALTER TABLE "+tables[0]+" ADD (EXTRA NUMBER)")
	execute(t, ctx, first, "UPDATE "+tables[0]+" SET V=30 WHERE ID=1")
	if _, err = first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if scalar(t, ctx, second, "SELECT V FROM "+tables[0]+" WHERE ID=1") != "20" {
		t.Fatal("DDL native boundary lost")
	}
	if _, err = first.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	execute(t, ctx, first, "UPDATE "+tables[0]+" SET V=40 WHERE ID=1")
	if _, err = first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if scalar(t, ctx, second, "SELECT V FROM "+tables[0]+" WHERE ID=1") != "40" {
		t.Fatal("commit not visible")
	}

	if _, err = first.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	expired, stopExpired := context.WithCancel(ctx)
	stopExpired()
	if err = first.Close(expired); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled close was not rejected")
	}
	if first.closed {
		t.Fatal("unsent close discarded active connection")
	}
	if _, err = first.Rollback(ctx); err != nil {
		t.Fatal("unsent close made transaction cleanup unreachable", err)
	}
	longAlias := strings.Repeat("a", 60)
	limited, e := first.Execute(ctx, "SELECT 1 AS \""+longAlias+"\",2 AS \""+longAlias+"b\" FROM SYS.DUAL", nil, Limits{Rows: 1, CellBytes: 64, ResultBytes: 1024})
	encodedLimit, _ := json.Marshal(limited)
	if e == nil || len(encodedLimit) > 1024 {
		t.Fatal("metadata/error escaped result budget", len(encodedLimit))
	}
	t.Log("distinct physical connections, ORA-00904, DDL and commit/rollback passed")

	execute(t, ctx, first, "INSERT INTO "+tables[1]+" VALUES(1,NULL,NULL)")
	execute(t, ctx, first, "INSERT INTO "+tables[1]+" VALUES(2,EMPTY_CLOB(),EMPTY_BLOB())")
	unicode := strings.Repeat("a", 8191) + "😀中文"
	execute(t, ctx, first, "INSERT INTO "+tables[1]+" VALUES(4,?,EMPTY_BLOB())", Parameter{Kind: LongText, Data: []byte(unicode)})
	u, err := first.Execute(ctx, "SELECT C FROM "+tables[1]+" WHERE ID=4", nil, Limits{Rows: 1, CellBytes: 8193, ResultBytes: maxResultBytes})
	if err != nil || !u.Rows[0][0].Truncated || string(u.Rows[0][0].Data) != strings.Repeat("a", 8191) || !utf8.Valid(u.Rows[0][0].Data) {
		t.Fatal("split surrogate/UTF8 cap corrupted")
	}
	for _, id := range []int{1, 2} {
		r := execute(t, ctx, first, fmt.Sprintf("SELECT C,B FROM %s WHERE ID=%d", tables[1], id))
		want := Text
		if id == 1 {
			want = Null
		}
		if r.Rows[0][0].Kind != want || len(r.Rows[0][0].Data) != 0 || r.Rows[0][1].Kind != map[bool]byte{true: Null, false: Binary}[id == 1] {
			t.Fatal("NULL/EMPTY LOB distinction lost")
		}
	}
	large := []byte(strings.Repeat("a", 3*1024*1024))
	execute(t, ctx, first, "INSERT INTO "+tables[2]+" VALUES(1,?)", Parameter{Kind: LongText, Data: large})
	execute(t, ctx, first, "INSERT INTO "+tables[3]+" VALUES(1,?)", Parameter{Kind: LongBinary, Data: large})
	execute(t, ctx, first, "INSERT INTO "+tables[1]+" VALUES(3,?,?)", Parameter{Kind: LongText, Data: large}, Parameter{Kind: LongBinary, Data: []byte("binary")})
	execute(t, ctx, first, "UPDATE "+tables[1]+" SET B=? WHERE ID=3", Parameter{Kind: LongBinary, Data: large})
	for _, q := range []string{"SELECT V FROM " + tables[2], "SELECT V FROM " + tables[3], "SELECT C FROM " + tables[1] + " WHERE ID=3", "SELECT B FROM " + tables[1] + " WHERE ID=3"} {
		r := execute(t, ctx, first, q)
		if !r.Rows[0][0].Truncated || len(r.Rows[0][0].Data) != maxCellBytes || r.Rows[0][0].ReadError {
			t.Fatal("large stream was not capped")
		}
		encoded, _ := json.Marshal(r)
		if len(encoded) > maxResultBytes {
			t.Fatal("JSON/base64 representation escaped total budget")
		}
	}
	if scalar(t, ctx, first, "SELECT SYS_CONTEXT('USERENV','SID') FROM SYS.DUAL") != original {
		t.Fatal("stream close changed connection")
	}
	t.Log("3MiB LONG/LONGRAW/CLOB/BLOB prefixes, NULL/EMPTY, cross-buffer surrogate and JSON budget passed")
}

func TestOracleWorkerCancellationKeepsOtherConnection(t *testing.T) {
	p, options := integrationProcess(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	first, e := p.Open(ctx, options)
	if e != nil {
		t.Fatal(e)
	}
	second, e := p.Open(ctx, options)
	if e != nil {
		t.Fatal(e)
	}
	defer first.Close(context.Background())
	defer second.Close(context.Background())
	short, stop := context.WithTimeout(ctx, 250*time.Millisecond)
	defer stop()
	done := make(chan error, 1)
	go func() { _, e := first.Execute(short, "BEGIN DBMS_SESSION.SLEEP(5); END;", nil, Limits{}); done <- e }()
	start := time.Now()
	if scalar(t, ctx, second, "SELECT 77 FROM SYS.DUAL") != "77" || time.Since(start) > 2*time.Second {
		t.Fatal("another connection blocked by running request")
	}
	e = <-done
	var native *Failure
	if !errors.As(e, &native) || native.Result.VendorCode != 1013 || !native.Result.Known {
		t.Fatalf("expected native cancellation acknowledgment, got %v", e)
	}
	if scalar(t, ctx, second, "SELECT 88 FROM SYS.DUAL") != "88" {
		t.Fatal("cancel killed shared process")
	}
	t.Log("request cancellation and independent connection survived")
	p.Close()
	if _, e = second.Execute(ctx, "SELECT 99 FROM SYS.DUAL", nil, Limits{}); !errors.Is(e, ErrLost) {
		t.Fatal("lost process silently reconnected")
	}
}

func driverFiles(t *testing.T, root string) []Artifact {
	t.Helper()
	store, err := NewStore(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := store.Available("oracle-23.26.3.0.0")
	if err != nil {
		t.Fatal("install designated JDBC driver before integration", err)
	}
	return files
}

func TestOracleMavenDriverPersistentInstallation(t *testing.T) {
	if os.Getenv("OPSCAIRN_JDBC_CT161") != "1" || os.Getenv("OPSCAIRN_JDBC_DOWNLOAD") != "1" {
		t.Skip("explicit CT161 artifact download not selected")
	}
	root := "/var/lib/opscairn-oracle-test/jdbc-stage1/data"
	store, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	files, err := store.Install(ctx, "oracle-23.26.3.0.0")
	if err != nil || len(files) != 1 {
		t.Fatal("Maven artifact install failed", err)
	}
	fresh, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	fresh.client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline installation check") })}
	reused, err := fresh.Install(ctx, "oracle-23.26.3.0.0")
	if err != nil || len(reused) != 1 || reused[0] != files[0] {
		t.Fatal("offline persistent reuse failed", err)
	}
	t.Log("unmodified Maven dependency hash verified, persisted receipt reused without network")
}

func TestLateAbandonedOpenIsRetiredWithoutReplacingOtherSession(t *testing.T) {
	p, options := integrationProcess(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	survivor, err := p.Open(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer survivor.Close(context.Background())
	body := &encoder{}
	for _, v := range []string{options.Engine, options.Host, "1521", options.Database, options.Username, options.Password} {
		body.text(v)
	}
	defer clear(body.Bytes())
	original, err := p.enqueue(ctx, opOpen, 0, 0, body.Bytes(), false)
	if err != nil {
		t.Fatal(err)
	}
	original.delivery.Lock()
	original.abandoned = true
	original.delivery.Unlock()
	response := <-original.output
	if response.err != nil || response.result.Handle == 0 {
		t.Fatal("late open failed", response.err)
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for p.retired.Load() == 0 {
		select {
		case <-timeout.C:
			t.Fatal("late open leaked original handle")
		case <-tick.C:
		}
	}
	stale := &Session{worker: p, handle: response.result.Handle, revision: response.result.Revision}
	if _, err = stale.Execute(ctx, "SELECT 1 FROM SYS.DUAL", nil, Limits{}); !errors.Is(err, ErrConflict) {
		t.Fatal("retired connection remained usable", err)
	}
	if scalar(t, ctx, survivor, "SELECT 42 FROM SYS.DUAL") != "42" {
		t.Fatal("retirement replaced or killed another connection")
	}
	t.Log("abandoned open retired by original request and terminal revision; other connection survived")
}

// Run this test in a separate test-binary invocation after the explicit install
// command. The only artifact lookup is Available; no Install or HTTP path runs.
func TestInstalledOracleDriverNewProcessOfflineQuery(t *testing.T) {
	p, options := integrationProcess(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := p.Open(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if scalar(t, ctx, session, "SELECT 314 FROM SYS.DUAL") != "314" {
		t.Fatal("cached worker query failed")
	}
	t.Log("separate test process loaded verified persistent package via Available and queried; no artifact install/download path")
}
