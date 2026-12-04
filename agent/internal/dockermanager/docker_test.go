package dockermanager

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

func exchange(t *testing.T, manager *Manager, request dockermanagement.Request) []dockermanagement.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	left, right := net.Pipe()
	defer right.Close()
	done := make(chan struct{})
	go func() { manager.Serve(ctx, left); close(done) }()
	if err := json.NewEncoder(right).Encode(request); err != nil {
		t.Fatal(err)
	}
	_ = right.SetReadDeadline(time.Now().Add(30 * time.Second))
	decoder := json.NewDecoder(right)
	var results []dockermanagement.Response
	for {
		var item dockermanagement.Response
		if err := decoder.Decode(&item); err != nil {
			t.Fatal(err)
		}
		results = append(results, item)
		if item.Done {
			_, _ = right.Write([]byte{1})
			break
		}
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Docker stream did not close")
	}
	return results
}

func TestMissingAndInvalidSocket(t *testing.T) {
	for _, host := range []string{"unix:///this/socket/does/not/exist", "tcp://localhost:2375"} {
		result := exchange(t, &Manager{Host: host}, dockermanagement.Request{Operation: "status"})
		if result[0].Code == "" {
			t.Fatal("unavailable socket reported success")
		}
	}
	if resultCode(context.DeadlineExceeded, true) != "outcome_unknown" {
		t.Fatal("mutation timeout was safe to retry")
	}
}

func testSocketPath(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return filepath.Join(t.TempDir(), "engine.sock")
	}
	// Darwin has a short sockaddr_un and admits only the standard user socket.
	home, err := os.MkdirTemp("/private/tmp", "opscairn-docker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".docker", "run")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "docker.sock")
}

func TestStatusCachePreservesSampleWithoutCachingLists(t *testing.T) {
	manager := &Manager{Host: testSocketPath(t)}
	probe := dockermanagement.Request{Operation: "status"}
	first := exchange(t, manager, probe)[0]
	if first.Code == "unsupported" {
		t.Skip("Docker socket support is unavailable on this platform")
	}
	if first.Code != "socket_missing" || first.SampledAt == "" {
		t.Fatalf("unexpected initial probe: %+v", first)
	}
	cached := exchange(t, manager, probe)[0]
	if cached.Code != first.Code || cached.SampledAt != first.SampledAt {
		t.Fatalf("cached probe changed its sample: %+v", cached)
	}
	list := exchange(t, manager, dockermanagement.Request{Operation: "list"})[0]
	if list.Code != first.Code || list.SampledAt == first.SampledAt {
		t.Fatalf("list reused the probe sample: %+v", list)
	}
	manager.statusExpires = time.Now()
	if refreshed := exchange(t, manager, probe)[0]; refreshed.SampledAt == first.SampledAt {
		t.Fatal("expired probe was reused")
	}
}

func TestListRefreshDiscoversSocketBeforeMissingCacheExpires(t *testing.T) {
	manager := &Manager{Host: testSocketPath(t)}
	probe := dockermanagement.Request{Operation: "status"}
	list := dockermanagement.Request{Operation: "list"}
	missing := exchange(t, manager, probe)[0]
	if missing.Code == "unsupported" {
		t.Skip("Docker socket support is unavailable on this platform")
	}
	if missing.Code != "socket_missing" {
		t.Fatalf("expected missing socket, got %q", missing.Code)
	}

	listener, err := net.Listen("unix", manager.Host)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("API-Version", "1.47")
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/version"):
			_, _ = w.Write([]byte(`{"Version":"test-engine"}`))
		default:
			http.NotFound(w, r)
		}
	})}
	go server.Serve(listener)
	defer server.Close()

	if cached := exchange(t, manager, probe)[0]; cached.SampledAt != missing.SampledAt {
		t.Fatal("ordinary status check did not reuse the missing-socket cache")
	}
	if refreshed := exchange(t, manager, list)[0]; refreshed.Code != "" {
		t.Fatalf("list did not see the new socket: %q", refreshed.Code)
	}
	if status := exchange(t, manager, probe)[0]; status.Version != "test-engine" || status.SampledAt == missing.SampledAt {
		t.Fatalf("status still returned the old sample: %+v", status)
	}
}

func TestLogFrameBudget(t *testing.T) {
	writer := &logWriter{remaining: 3, send: func(r dockermanagement.Response) error { return nil }}
	if _, err := writer.Write([]byte("1234")); err != errLogLimit {
		t.Fatal("log budget not enforced", err)
	}
	if err := copyLogs(writer, strings.NewReader("\x01\x00\x00\x00\xff\xff\xff\xff")); err != errLogLimit {
		t.Fatal("oversize frame was allocated", err)
	}
}

func TestRealDockerEngine(t *testing.T) {
	id := os.Getenv("OPSCAIRN_DOCKER_TEST_ID")
	if id == "" {
		t.Skip("requires an explicitly owned fixture container")
	}
	if !dockermanagement.ValidID(id) {
		t.Fatal("invalid fixture id")
	}
	manager := &Manager{Host: "unix:///var/run/docker.sock"}
	for _, operation := range []string{"status", "list", "inspect", "stop", "start", "restart", "inspect", "logs"} {
		request := dockermanagement.Request{Operation: operation}
		if operation != "status" && operation != "list" {
			request.ID = id
		}
		if operation == "logs" {
			request.Tail = 20
		}
		results := exchange(t, manager, request)
		final := results[len(results)-1]
		if final.Code != "" {
			t.Fatalf("%s failed: %s", operation, final.Code)
		}
		raw, _ := json.Marshal(results)
		if strings.Contains(string(raw), "Env") || strings.Contains(string(raw), "Cmd") {
			t.Fatal("raw inspect data leaked")
		}
		if operation == "logs" && !strings.Contains(string(raw), "docker-fixture-ready") {
			t.Fatal("real log missing")
		}
	}
}

func TestRealFollowCancellation(t *testing.T) {
	id := os.Getenv("OPSCAIRN_DOCKER_TEST_ID")
	if id == "" {
		t.Skip("requires an explicitly owned fixture")
	}
	if !dockermanagement.ValidID(id) {
		t.Fatal("invalid fixture")
	}
	left, right := net.Pipe()
	done := make(chan struct{})
	go func() { (&Manager{Host: "unix:///var/run/docker.sock"}).Serve(context.Background(), left); close(done) }()
	if err := json.NewEncoder(right).Encode(dockermanagement.Request{Operation: "logs", ID: id, Tail: 1, Follow: true}); err != nil {
		t.Fatal(err)
	}
	right.SetReadDeadline(time.Now().Add(5 * time.Second))
	var first dockermanagement.Response
	if err := json.NewDecoder(right).Decode(&first); err != nil || first.Chunk == "" {
		t.Fatal("follow did not produce real data", err, first.Code)
	}
	right.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("disconnect did not cancel SDK stream")
	}
}

func TestDeniedAndRefusedSocket(t *testing.T) {
	filename := testSocketPath(t)
	listener, err := net.Listen("unix", filename)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(filename, 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		results := exchange(t, &Manager{Host: filename}, dockermanagement.Request{Operation: "status"})
		if results[0].Code != "permission_denied" {
			t.Fatal("wrong denied socket result", results[0].Code)
		}
	}
	if err := os.Chmod(filename, 0600); err != nil {
		t.Fatal(err)
	}
	// Preserve an existing socket inode after closing its listener.
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	listener.Close()
	results := exchange(t, &Manager{Host: filename}, dockermanagement.Request{Operation: "status"})
	if results[0].Code != "unavailable" {
		t.Fatal("refused socket falsely classified", results[0].Code)
	}
}
