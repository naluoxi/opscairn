package oracleworker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func nativeTestRequest(t *testing.T) (string, OpenRequest) {
	t.Helper()
	root := os.Getenv("OPSCAIRN_ORACLE_NATIVE_TEST_ROOT")
	if root == "" || runtime.GOOS != "linux" {
		t.Skip("dedicated CT161 native client profiles not selected")
	}
	if root != "/var/lib/opscairn-oracle-test" {
		t.Fatal("native tests require the designated CT161 instance")
	}
	payload, err := os.ReadFile(filepath.Join(root, "client19-test-private.json"))
	if err != nil {
		t.Fatal("private native test account unavailable")
	}
	defer clear(payload)
	var secret struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Database string `json:"database"`
	}
	if json.Unmarshal(payload, &secret) != nil || secret.Username != "OPSC_CLIENT19_TEST" || secret.Database != "FREEPDB1" {
		t.Fatal("not the designated native test account")
	}
	return root, OpenRequest{Host: "127.0.0.1", Port: 1521, Service: secret.Database, Username: secret.Username, Password: secret.Password,
		SQL: "SELECT NULL AS N, '中文' AS TEXT, 9223372036854775807 AS BIG FROM DUAL", TimeoutMS: 10000}
}

func TestNativeProfileIsolation(t *testing.T) {
	root, request := nativeTestRequest(t)
	profiles := []Profile{
		{Worker: root + "/oracle-worker", LibraryDir: root + "/clients/19/instantclient_19_33", ClientVersion: "19.33.0.0.0"},
		{Worker: root + "/oracle-worker", LibraryDir: root + "/clients/23/instantclient_23_26", ClientVersion: "23.26.4.0.0"},
	}
	var wg sync.WaitGroup
	for _, profile := range profiles {
		wg.Go(func() {
			result, err := Call(context.Background(), profile, request)
			if err != nil || result.ClientVersion != profile.ClientVersion || result.LoadedLibrary == "" {
				t.Errorf("native profile %s failed, code=%s", profile.ClientVersion, result.ErrorCode)
				return
			}
			if len(result.Rows) != 1 || len(result.Rows[0]) != 3 || result.Rows[0][0] != nil || *result.Rows[0][1] != "中文" || *result.Rows[0][2] != "9223372036854775807" {
				t.Errorf("native profile %s lost result values", profile.ClientVersion)
			}
		})
	}
	wg.Wait()
	wrong := profiles[1]
	wrong.ClientVersion = "99.0.0.0.0"
	request.SQL = "SELECT THIS_MUST_NOT_REACH_THE_DATABASE FROM DUAL"
	result, err := Call(context.Background(), wrong, request)
	if !errors.Is(err, ErrProcess) || result.ErrorCode != "oracle_client_identity_changed" || len(result.Rows) != 0 {
		t.Fatal("changed client profile was not rejected before SQL")
	}
}

func TestNativeWorkerIncompleteInputDeadline(t *testing.T) {
	root, _ := nativeTestRequest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, root+"/oracle-worker")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	cmd.WaitDelay = time.Second
	started := time.Now()
	if err := cmd.Run(); err == nil || ctx.Err() == nil || time.Since(started) > 2*time.Second {
		t.Fatal("worker waiting for stdin EOF was not killed and reaped")
	}
}

func TestNativeProfileRejectsBeforeNetwork(t *testing.T) {
	root, request := nativeTestRequest(t)
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	request.Port = listener.Addr().(*net.TCPAddr).Port
	request.TimeoutMS = 2000
	profile := Profile{Worker: root + "/oracle-worker", LibraryDir: root + "/clients/23/instantclient_23_26", ClientVersion: "99.0.0.0.0"}
	result, err := Call(context.Background(), profile, request)
	if !errors.Is(err, ErrProcess) || result.ErrorCode != "oracle_client_identity_changed" {
		t.Fatal("client mismatch was not rejected before connecting")
	}
	if err := listener.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err == nil {
		conn.Close()
		t.Fatal("mismatched client reached the target listener")
	}
	if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatal("listener observation failed")
	}
}

func TestNativeWorkerBoundedClob(t *testing.T) {
	root, request := nativeTestRequest(t)
	profile := Profile{Worker: root + "/oracle-worker", LibraryDir: root + "/clients/23/instantclient_23_26", ClientVersion: "23.26.4.0.0"}
	request.SQL = "SELECT TO_CLOB(RPAD('中',1000,'中'))" + strings.Repeat(" || TO_CLOB(RPAD('中',1000,'中'))", 79) + " AS VALUE FROM DUAL"
	result, err := Call(context.Background(), profile, request)
	if err != nil || !result.Truncated || len(result.Rows) != 1 || len(result.Rows[0]) != 1 || result.Rows[0][0] == nil {
		t.Fatalf("streaming CLOB failed, code=%s", result.ErrorCode)
	}
	value := *result.Rows[0][0]
	if len(value) > 64*1024 || !utf8.ValidString(value) || strings.Trim(value, "中") != "" {
		t.Fatal("CLOB exceeded cell bound or cut a Unicode character")
	}
}

func TestNativeWorkerBinaryPreservesBytes(t *testing.T) {
	root, request := nativeTestRequest(t)
	profile := Profile{Worker: root + "/oracle-worker", LibraryDir: root + "/clients/23/instantclient_23_26", ClientVersion: "23.26.4.0.0"}
	request.SQL = "SELECT HEXTORAW('00FF8041'), TO_BLOB(HEXTORAW('00FF8041')), TO_BLOB(NULL) FROM DUAL"
	result, err := Call(context.Background(), profile, request)
	if err != nil || result.Truncated || len(result.Rows) != 1 || len(result.Rows[0]) != 3 {
		t.Fatal("native binary query failed", result.ErrorCode)
	}
	row := result.Rows[0]
	if row[0] == nil || *row[0] != "base64:AP+AQQ==" || row[1] == nil || *row[1] != *row[0] {
		t.Fatal("RAW/BLOB lost original bytes")
	}
	if row[2] != nil {
		t.Fatal("NULL BLOB became a binary value")
	}
	for _, expression := range []string{"EMPTY_BLOB()", "EMPTY_CLOB()"} {
		request.SQL = "SELECT " + expression + " FROM DUAL"
		r, err := Call(context.Background(), profile, request)
		// These expression locators fail native OCI reading on this server.
		// Preserve that failure rather than silently inventing NULL/empty bytes.
		if err == nil || r.ErrorCode != "ORA-22275" || len(r.Rows) != 0 {
			t.Errorf("%s lost its native unreadable-locator error", expression)
		}
	}
}
