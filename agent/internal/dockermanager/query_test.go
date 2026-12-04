package dockermanager

import (
	"encoding/json"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

func TestAIQueryDoesNotInspectOrReadLogs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux Unix-socket backend")
	}
	filename := t.TempDir() + "/engine.sock"
	listener, err := net.Listen("unix", filename)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	var forbidden atomic.Int32
	var filtered atomic.Bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("API-Version", "1.47")
		case strings.HasSuffix(r.URL.Path, "/version"):
			_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": "1.47", "MinAPIVersion": "1.24", "Version": "fixture"})
		case strings.HasSuffix(r.URL.Path, "/containers/json") && r.Method == "GET":
			if strings.Contains(r.URL.Query().Get("filters"), id) {
				filtered.Store(true)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": id, "Names": []string{"/fixture-container"}, "State": "running", "Labels": map[string]string{"password": "must-not-leak"}}})
		default:
			forbidden.Add(1)
			w.WriteHeader(500)
		}
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	for _, selected := range []string{"", id} {
		result := exchange(t, &Manager{Host: filename}, dockermanagement.Request{Operation: "query", ID: selected})[0]
		if result.Code != "" || !result.Done {
			t.Fatal("query failed", result.Code)
		}
		item := result.Container
		if selected == "" {
			if len(result.Containers) != 1 {
				t.Fatal("container missing")
			}
			item = &result.Containers[0]
		}
		if item == nil || item.ID != id || item.Health != "unknown" {
			t.Fatal("missing structured health must remain unknown", item)
		}
		raw, _ := json.Marshal(result)
		if strings.Contains(string(raw), "must-not-leak") {
			t.Fatal("arbitrary Engine fields leaked")
		}
	}
	if forbidden.Load() != 0 || !filtered.Load() {
		t.Fatal("query used forbidden endpoints or omitted exact-ID filter")
	}
}
