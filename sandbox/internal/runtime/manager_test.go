package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
	"github.com/naluoxi/opscairn/sandbox/internal/egress"
)

// This fixture exercises the official SDK including auth, streaming and
// policy readback without requiring Docker, Kubernetes or privileged mounts.
type fixture struct {
	mu                       sync.Mutex
	server                   *httptest.Server
	config                   Config
	t                        *testing.T
	mounts                   map[string]int
	creates, commands, kills int
	deletes                  int
	failDelete               bool
	finalizeAfterPoll        bool
	policyMode               string
	sandbox                  *osb.SandboxInfo
	req                      osb.CreateSandboxRequest
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, mounts: make(map[string]int), policyMode: "dns+nft"}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	// The per-test directory includes the full test name and can exceed
	// the Unix socket path limit under macOS's default TMPDIR.
	dir, err := os.MkdirTemp("", "oc-vol-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "vol.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.volume(conn)
			conn.Close()
		}
	}()
	f.config = Config{Endpoint: f.server.URL, VolumeSocket: socket, Image: "example:1", APIKey: "fixture"}
	return f
}

func (f *fixture) volume(conn net.Conn) {
	var req struct {
		Action, ID string
		IDs        []string
		GiB        int
	}
	if json.NewDecoder(conn).Decode(&req) != nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	status := volumeStatus{OK: true, Backend: "docker"}
	switch req.Action {
	case "ensure":
		if !validID.MatchString(req.ID) || req.GiB < 1 {
			f.t.Error("unsafe volume request")
		}
		status.WorkspaceCIDRs = []string{"172.17.0.0/16"}
		f.mounts[req.ID]++
	case "delete":
		if f.sandbox != nil {
			f.t.Error("volume deleted before runtime termination")
		}
		status.OK = !f.failDelete
		if status.OK {
			delete(f.mounts, req.ID)
			f.deletes++
		}
	case "usage":
		status.Usage = map[string]int64{}
		for _, id := range req.IDs {
			status.Usage[id] = 1234
		}
	case "status":
		status.TotalMiB, status.UsedMiB = 4096, 512
	default:
		f.t.Error("unexpected action")
	}
	json.NewEncoder(conn).Encode(status)
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		if r.Header.Get("Open-Sandbox-Api-Key") != "fixture" {
			f.t.Error("missing lifecycle auth")
		}
	} else {
		if r.Header.Get("Open-Sandbox-Api-Key") != "" {
			f.t.Error("management credential reached workload")
		}
		hash := sha256.Sum256([]byte(r.Header.Get("X-Execd-Access-Token")))
		if fmt.Sprintf("sha256:%x", hash) != f.req.Env["EXECD_ACCESS_TOKEN"] {
			f.t.Error("invalid runtime authorization")
		}
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/sandboxes":
		reply(osb.ListSandboxesResponse{})
	case "POST /v1/sandboxes":
		if err := json.NewDecoder(r.Body).Decode(&f.req); err != nil {
			f.t.Error(err)
		}
		if f.req.Env["TMPDIR"] != "/dev/shm" {
			f.t.Error("execd output would use the container writable layer")
		}
		f.creates++
		if f.sandbox != nil {
			f.t.Error("runtime overlap")
		}
		f.sandbox = &osb.SandboxInfo{ID: "test", Metadata: f.req.Metadata, Status: osb.SandboxStatus{State: osb.StateRunning}}
		reply(f.sandbox)
	case "GET /v1/sandboxes/test":
		if f.sandbox == nil {
			w.WriteHeader(404)
			reply(map[string]string{"code": "NOT_FOUND"})
			return
		}
		reply(f.sandbox)
		if f.finalizeAfterPoll && f.sandbox.Status.Reason == "DELETING" {
			f.sandbox = nil
		}
	case "GET /v1/sandboxes/test/endpoints/44772":
		reply(osb.Endpoint{Endpoint: f.server.URL + "/execd"})
	case "GET /v1/sandboxes/test/endpoints/18080":
		reply(osb.Endpoint{Endpoint: f.server.URL + "/egress", Headers: map[string]string{"OPENSANDBOX-EGRESS-AUTH": "fixture"}})
	case "GET /execd/ping":
		reply("pong")
	case "GET /egress/policy":
		policy, _, _ := egress.Compile(f.req.NetworkPolicy)
		reply(osb.PolicyStatusResponse{Status: "ok", EnforcementMode: f.policyMode, Policy: policy})
	case "POST /execd/command":
		var cmd osb.RunCommandRequest
		if json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.UID == nil || *cmd.UID != 1000 || cmd.GID == nil || *cmd.GID != 1000 || cmd.Cwd != "/workspace" || cmd.Timeout < 1 {
			f.t.Error("invalid command identity or timeout")
		}
		if cmd.Envs["TMPDIR"] != "/workspace/.tmp" || cmd.Envs["HOME"] != "/workspace" {
			f.t.Error("command directories outside the quota volume")
		}
		f.commands++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"init\",\"text\":\"task\"}\n\n")
		if cmd.Argv[0] == "/bin/mkdir" {
			fmt.Fprint(w, "data: {\"type\":\"execution_complete\",\"exit_code\":0}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"type\":\"stdout\",\"text\":\"out\"}\n\ndata: {\"type\":\"stderr\",\"text\":\"err\"}\n\ndata: {\"type\":\"error\",\"error\":{\"ename\":\"CommandExecError\",\"exit_code\":7}}\n\n")
		}
	case "DELETE /v1/sandboxes/test":
		f.kills++
		if f.finalizeAfterPoll {
			f.sandbox.Status = osb.SandboxStatus{State: osb.StateStopping, Reason: "DELETING"}
		} else {
			f.sandbox = nil
		}
		w.WriteHeader(204)
	default:
		f.t.Errorf("unexpected SDK call: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(404)
	}
}

func (f *fixture) manager(dir string) *Manager {
	f.t.Helper()
	m, err := New(f.config, dir)
	if err != nil {
		f.t.Fatal(err)
	}
	m.probe(f.t.Context())
	if !m.Resources().Ready {
		f.t.Fatal("not ready")
	}
	return m
}

func TestProbeFailureKeepsLastDiskSample(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	m.config.VolumeSocket = filepath.Join(t.TempDir(), "offline.sock")
	m.probe(t.Context())
	r := m.Resources()
	if r.Ready || r.DiskTotalMiB != 4096 || r.DiskUsedMiB != 512 {
		t.Fatalf("expected offline with cached disk metrics: %+v", r)
	}
	m.config.VolumeSocket = f.config.VolumeSocket
	m.probe(t.Context())
	if !m.Resources().Ready {
		t.Fatal("storage readiness was not restored")
	}
}

func TestLifecycle(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	m := f.manager(dir)
	c := workspace.DefaultConfig()
	c.MemoryMiB = 256
	c.TotalDiskGiB = c.DiskGiB
	m.Configure(c)
	if m.Resources().Volumes != 0 || f.creates != 0 {
		t.Fatal("not lazy")
	}
	id := randomID()
	run := func() {
		t.Helper()
		var output []workspace.Output
		res, err := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "workspace_execute_shell", Command: "fixture"}, func(o workspace.Output) { output = append(output, o) })
		if err != nil || res.ExitCode != 7 || len(output) != 2 || output[0].Stream != "stdout" || output[1].Stream != "stderr" {
			t.Fatalf("execution: %+v %v", res, err)
		}
	}
	run()
	run()
	l := m.state.Workspaces[id]
	pvc := f.req.Volumes[0].PVC
	if pvc == nil || pvc.ClaimName != "opscairn-"+l.Volume || *pvc.CreateIfNotExists || *pvc.DeleteOnSandboxTermination || f.req.Volumes[0].Host != nil || f.creates != 1 || f.req.NetworkPolicy.DefaultAction != "deny" {
		t.Fatal("sandbox lifetime or mount defaults")
	}
	if res, _ := m.Execute(t.Context(), workspace.Request{WorkspaceID: randomID(), Tool: "workspace_list"}, nil); res.Code != "workspace_disk_limit" {
		t.Fatal("node disk budget")
	}
	l.active = 1
	l.LastUsed = time.Now().Add(-24 * time.Hour)
	if err := m.maintain(t.Context(), id, l, time.Now()); err != nil || f.kills != 0 {
		t.Fatal("busy runtime reaped")
	}
	l.active = 0
	if err := m.maintain(t.Context(), id, l, time.Now()); err != nil || f.kills != 1 || f.deletes != 0 {
		t.Fatalf("reaping: %v", err)
	}
	run()
	if f.mounts[l.Volume] != 2 || f.creates != 2 {
		t.Fatal("volume not reused")
	}
	// A connector restart forgets execution credentials. It must retire only
	// its own old runtime and reopen the recorded volume on next access.
	m = f.manager(dir)
	if m.state.Config != c {
		t.Fatal("lost configuration")
	}
	run()
	if f.kills != 2 || f.mounts[l.Volume] != 3 {
		t.Fatal("restart did not reconcile")
	}
	f.mu.Lock()
	f.failDelete = true
	f.mu.Unlock()
	res, _ := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "delete"}, nil)
	if res.Code != "workspace_cleanup_pending" || f.kills != 3 {
		t.Fatal("lost deletion intent")
	}
	f.mu.Lock()
	f.failDelete = false
	f.mu.Unlock()
	m = f.manager(dir)
	if err := m.maintain(t.Context(), id, m.state.Workspaces[id], time.Now()); err != nil {
		t.Fatal(err)
	}
	if f.deletes != 1 || m.Resources().ReservedGiB != 0 {
		t.Fatal("failed cleanup retry")
	}
	late := workspace.Request{WorkspaceID: id, Tool: "workspace_list"}
	remove := workspace.Request{WorkspaceID: id, Tool: "delete"}
	done := m.Track(late)
	deleted := m.Track(remove)
	if _, err := m.Execute(t.Context(), remove, nil); err != nil {
		t.Fatal(err)
	}
	deleted()
	if res, _ := m.Execute(t.Context(), late, nil); res.Code != "workspace_unavailable" || f.creates != 3 {
		t.Fatal("late dispatch recreated a deleted workspace")
	}
	done()
	if len(m.dispatches) != 0 {
		t.Fatal("retained completed dispatches")
	}
}

func TestSafetyChecks(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	f.policyMode = "dns"
	id := randomID()
	res, _ := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "workspace_list"}, nil)
	if res.Code != "workspace_network_policy" || f.commands != 0 {
		t.Fatal("ran with DNS-only filtering")
	}
	f.mu.Lock()
	f.sandbox.Metadata["opscairn-volume"] = randomID()
	f.mu.Unlock()
	res, _ = m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "delete"}, nil)
	if res.Code != "workspace_cleanup_pending" || f.deletes != 0 || f.kills != 0 {
		t.Fatal("deleted foreign data")
	}
	if _, err := New(Config{Endpoint: "http://example.invalid", Image: "test", APIKey: "fixture"}, t.TempDir()); err == nil {
		t.Fatal("insecure endpoint accepted")
	}
	if err := os.WriteFile(m.path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(f.config, filepath.Dir(m.path)); err == nil {
		t.Fatal("lost journal silently replaced")
	}
}

func TestRetentionDisabledByDefault(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	id := randomID()
	l := &lease{Prepared: true, Volume: randomID(), LastUsed: time.Now().Add(-31 * 24 * time.Hour), GiB: 1}
	m.state.Workspaces[id] = l
	if err := m.maintain(context.Background(), id, l, time.Now()); err != nil || f.deletes != 0 {
		t.Fatal("unexpected retention deletion")
	}
	c := workspace.DefaultConfig()
	c.RetentionDays = 30
	m.Configure(c)
	if err := m.maintain(context.Background(), id, l, time.Now()); err != nil || f.deletes != 1 {
		t.Fatal("cleanup not performed")
	}
}

func TestNodeAdmission(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	id := randomID()
	c := m.state.Config
	c.MaxConcurrent = 1
	c.MemoryMiB = 512
	m.Configure(c)
	m.node.MemoryTotalMiB = 256
	req := workspace.Request{WorkspaceID: id, Tool: "workspace_list"}
	if res, _ := m.Execute(t.Context(), req, nil); res.Code != "workspace_resource_limit" || m.Resources().Volumes != 0 {
		t.Fatal("allocated despite insufficient capacity")
	}
	m.node.MemoryTotalMiB = 4096
	m.state.Workspaces[id] = &lease{Volume: randomID(), active: 1, Prepared: true, GiB: 5}
	if res, _ := m.Execute(t.Context(), req, nil); res.Code != "workspace_concurrency_limit" || f.creates != 0 {
		t.Fatal("concurrency limit bypassed")
	}
	if res, _ := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "delete"}, nil); res.Code != "workspace_cleanup_pending" || f.deletes != 0 {
		t.Fatal("removed a busy volume")
	}
	m.state.Workspaces[id].active = 0
	if err := m.maintain(t.Context(), id, m.state.Workspaces[id], time.Now()); err != nil || f.deletes != 1 {
		t.Fatalf("deferred removal: %v", err)
	}
}
