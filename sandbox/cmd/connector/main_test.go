package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestEnrollOnlyToTrustedOrigin(t *testing.T) {
	for _, base := range []string{"http://example.invalid", "https://a:b@example.invalid", "https://example.invalid?next=test", "file:///tmp"} {
		if _, err := enroll(t.Context(), base, workspace.Enrollment{}); err == nil || !strings.Contains(err.Error(), "HTTPS") {
			t.Fatal("unsafe origin", base, err)
		}
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Method != http.MethodPost || req.URL.Path != "/panel/api/sandbox/enroll" {
			t.Error("registration token forwarded to unexpected route")
		}
		http.Redirect(w, req, "/untrusted", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	if _, err := enroll(t.Context(), server.URL+"/panel", workspace.Enrollment{Token: "test"}); err == nil || calls.Load() != 1 {
		t.Fatal("followed registration redirect", err)
	}
}

func TestResultEventSize(t *testing.T) {
	for _, n := range []int{workspace.MaxFileBytes, 3 << 20} {
		ev := resultEvent(17, workspace.Result{Data: make([]byte, n)})
		var result workspace.Result
		if ev.Id != 17 || json.Unmarshal(ev.GetResultJson(), &result) != nil {
			t.Fatal("missing response")
		}
		if n == workspace.MaxFileBytes && len(result.Data) != n || n > workspace.MaxFileBytes && result.Code != "workspace_outcome_unknown" {
			t.Fatal("wrong result size", n, result.Code)
		}
	}
}
