package runtime

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestKubernetesDeletionWaitsForFinalizers(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	m := f.manager(dir)
	id := randomID()
	l := &lease{ID: "test", Volume: randomID(), GiB: 1, LastUsed: time.Now(), Prepared: true}
	m.state.Workspaces[id] = l
	f.mu.Lock()
	f.sandbox = &osb.SandboxInfo{ID: l.ID, Metadata: owner(id, l),
		Status: osb.SandboxStatus{State: osb.StateStopping, Reason: "DELETING"}}
	f.mu.Unlock()
	// A restart or a retry during finalization must not attach a second Pod.
	if _, err := m.start(t.Context(), id, l, workspace.DefaultConfig()); !errors.Is(err, errTerminationPending) {
		t.Fatalf("recreated a terminating workspace: %v", err)
	}
	r, err := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "delete"}, nil)
	if err != nil || r.Code != "workspace_cleanup_pending" || f.kills != 0 || f.creates != 0 || f.deletes != 0 {
		t.Fatal("repeated deletion or released the PVC early")
	}
	m = f.manager(dir)
	l = m.state.Workspaces[id]
	now := time.Now()
	err = m.maintain(t.Context(), id, l, now)
	if !l.Deleting || !errors.Is(err, errTerminationPending) || f.kills != 0 || f.deletes != 0 {
		t.Fatal("lost pending cleanup on restart")
	}
	if l.warnMaintenance(err, now) || l.warnMaintenance(err, now.Add(time.Minute)) ||
		!l.warnMaintenance(err, now.Add(2*time.Minute)) || l.warnMaintenance(err, now.Add(121*time.Second)) {
		t.Fatal("termination warning cadence")
	}
	if !l.warnMaintenance(errVolume, now) || l.warnMaintenance(nil, now) {
		t.Fatal("unrelated failures must still be reported")
	}
	f.mu.Lock()
	f.sandbox = nil
	f.mu.Unlock()
	if err := m.maintain(t.Context(), id, l, now); err != nil || f.deletes != 1 || m.Resources().Volumes != 0 {
		t.Fatal("orphaned PVC after finalization")
	}
}

func TestKubernetesCreateValidation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		code       string
		message    string
		rejectHash bool
		attempts   int32
	}{
		{"signed direct endpoint", 400, "SANDBOX::INVALID_PARAMETER", gatewayRequired, true, 3},
		{"no server signing", 400, "SANDBOX::INVALID_PARAMETER", gatewayRequired, false, 2},
		{"other validation failure", 400, "SANDBOX::INVALID_PARAMETER", "unexpected", false, 1},
		{"wrong code", 400, "ACCESS_DENIED", gatewayRequired, false, 1},
		{"unknown outcome", 503, "SANDBOX::INVALID_PARAMETER", gatewayRequired, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req osb.CreateSandboxRequest
				if r.Method != http.MethodPost || r.URL.Path != "/v1/sandboxes" || json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("unexpected lifecycle request")
				}
				status := 403
				res := osb.ErrorResponse{Code: "FORBIDDEN", Message: "fixture stop"}
				switch attempts.Add(1) {
				case 1:
					if !req.SecureAccess || req.Env["EXECD_ACCESS_TOKEN"] != "" {
						t.Error("gateway authentication missing")
					}
					status = tc.status
					res.Code, res.Message = tc.code, tc.message
				case 2:
					if req.SecureAccess || !strings.HasPrefix(req.Env["EXECD_ACCESS_TOKEN"], "sha256:") {
						t.Error("direct endpoint without fallback verifier")
					}
					if tc.rejectHash {
						status = 400
						res.Code, res.Message = "SANDBOX::INVALID_PARAMETER", serverManagedToken
					}
				case 3:
					if req.SecureAccess || req.Env["EXECD_ACCESS_TOKEN"] != "" {
						t.Error("server-managed signing was not honored")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				json.NewEncoder(w).Encode(res)
			}))
			defer server.Close()
			m, err := New(Config{Endpoint: server.URL, APIKey: "fixture", Image: "example:1"}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			opts := options("example:1", randomID(), &lease{Volume: randomID()}, workspace.DefaultConfig())
			if _, err := create(t.Context(), m.conn, opts, false); err == nil || attempts.Load() != tc.attempts {
				t.Fatalf("unexpected create sequence: %d", attempts.Load())
			}
		})
	}
}

func TestEndpointAuthentication(t *testing.T) {
	for _, headers := range []map[string]string{
		nil, {execdHeader: " "}, {"OPEN-SANDBOX-API-KEY": "fixture", execdHeader: "access"},
		{"OpenSandbox-Secure-Access": "same", execdHeader: "same"},
	} {
		if authenticatedHeader(headers, execdHeader) {
			t.Fatal("unsafe endpoint accepted")
		}
	}
	if !authenticatedHeader(map[string]string{"X-ExecD-Access-Token": "access"}, execdHeader) {
		t.Fatal("valid endpoint rejected")
	}
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	m, err := New(Config{Endpoint: server.URL, APIKey: "fixture", Image: "example:1"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.sdk.ListSandboxInfos(t.Context(), osb.ListOptions{}); err == nil || redirected.Load() {
		t.Fatal("SDK followed a lifecycle redirect")
	}
}
