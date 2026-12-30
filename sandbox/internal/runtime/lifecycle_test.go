package runtime

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestColdStartRetention(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	m := f.manager(dir)
	id := randomID()
	old := workspace.DefaultConfig()
	old.RetentionDays = 1
	m.state.Workspaces[id] = &lease{Volume: randomID(), LastUsed: time.Now().Add(-48 * time.Hour), Prepared: true, GiB: 1}
	if err := m.Configure(old); err != nil {
		t.Fatal(err)
	}

	m = f.manager(dir)
	l := m.state.Workspaces[id]
	keep := func() {
		t.Helper()
		if err := m.maintain(t.Context(), id, l, time.Now()); err != nil || f.deletes != 0 {
			t.Fatalf("removed a volume with stale retention settings: %v", err)
		}
	}
	keep()
	// A failed configuration write must not enable expiry or prevent a retry.
	if err := os.Mkdir(m.path+".pending", 0700); err != nil {
		t.Fatal(err)
	}
	if m.Configure(workspace.DefaultConfig()) == nil || m.state.Config != old {
		t.Fatal("accepted unpersisted settings")
	}
	keep()
	if err := os.Remove(m.path + ".pending"); err != nil {
		t.Fatal(err)
	}
	if err := m.Configure(workspace.DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	keep()
	if f.manager(dir).state.Config != workspace.DefaultConfig() {
		t.Fatal("configuration retry was not durable")
	}
	if err := m.Configure(old); err != nil {
		t.Fatal(err)
	}
	m = f.manager(dir)
	l = m.state.Workspaces[id]
	keep()
	if err := m.Configure(old); err != nil {
		t.Fatal(err)
	}
	if err := m.maintain(t.Context(), id, l, time.Now()); err != nil || f.deletes != 1 {
		t.Fatalf("unchanged settings did not resume retention: %v", err)
	}
}

func TestFailedExpiryIntentFollowsUpdatedRetention(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	m := f.manager(dir)
	id := randomID()
	l := &lease{Volume: randomID(), LastUsed: time.Now().Add(-48 * time.Hour), Prepared: true, GiB: 1}
	m.state.Workspaces[id] = l
	c := workspace.DefaultConfig()
	c.RetentionDays = 1
	if err := m.Configure(c); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.path+".pending", 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.maintain(t.Context(), id, l, time.Now()); err == nil || l.Deleting || f.deletes != 0 {
		t.Fatal("retained an uncommitted deletion intent")
	}
	if err := os.Remove(m.path + ".pending"); err != nil {
		t.Fatal(err)
	}
	if err := m.Configure(workspace.DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	if err := m.maintain(t.Context(), id, l, time.Now()); err != nil || f.deletes != 0 || m.Resources().Volumes != 1 {
		t.Fatal("deleted a volume after retention was disabled")
	}

	// Once the deletion intent has committed, changing retention must not
	// strand a partially removed volume, even across a restart.
	if err := m.Configure(c); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failDelete = true
	f.mu.Unlock()
	if err := m.maintain(t.Context(), id, l, time.Now()); err == nil || !l.Deleting {
		t.Fatal("lost the committed deletion intent")
	}
	f.mu.Lock()
	f.failDelete = false
	f.mu.Unlock()
	m = f.manager(dir)
	if err := m.Configure(workspace.DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	if err := m.maintain(t.Context(), id, m.state.Workspaces[id], time.Now()); err != nil || f.deletes != 1 || m.Resources().Volumes != 0 {
		t.Fatal("failed to resume a committed deletion")
	}
}

func TestFailedReservationPreservesLease(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	id := randomID()
	lastUsed := time.Now().Add(-time.Hour)
	l := &lease{Volume: randomID(), LastUsed: lastUsed, Prepared: true, GiB: 1}
	m.state.Workspaces[id] = l
	if err := m.Configure(workspace.DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.path+".pending", 0700); err != nil {
		t.Fatal(err)
	}
	res, err := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "workspace_list"}, nil)
	if err != nil || res.Code != "workspace_storage_unavailable" || f.creates != 0 {
		t.Fatalf("unexpected reservation failure: %v %+v", err, res)
	}
	if r := m.Resources(); r.Running != 0 || r.ActiveTasks != 0 || l.Provisioning || l.cpu != 0 || l.memory != 0 || l.LastUsed != lastUsed {
		t.Fatalf("failed reservation changed the lease: %+v", r)
	}
}

func TestCancelledAdmissionDoesNotWaitForLifecycle(t *testing.T) {
	m := newFixture(t).manager(t.TempDir())
	c := workspace.DefaultConfig()
	c.MaxConcurrent = 1
	if err := m.Configure(c); err != nil {
		t.Fatal(err)
	}
	id := randomID()
	l := &lease{Volume: randomID(), ID: "test", LastUsed: time.Now(), Prepared: true, GiB: 1}
	m.state.Workspaces[id] = l
	if !l.gate.TryLock() {
		t.Fatal("could not hold lifecycle gate")
	}
	defer l.gate.Unlock()
	for _, target := range []string{id, randomID()} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		done := make(chan error, 1)
		go func() {
			_, err := m.Execute(ctx, workspace.Request{WorkspaceID: target, Tool: "workspace_list"}, nil)
			done <- err
		}()
		select {
		case err := <-done:
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("unexpected cancellation: %v", err)
			}
		case <-time.After(time.Second):
			cancel()
			t.Fatalf("still blocked on lifecycle gate (waiting for own lease: %v)", target == id)
		}
	}
}

func TestFailedStartupVolumeLifetime(t *testing.T) {
	for _, existing := range []bool{false, true} {
		f := newFixture(t)
		dir := t.TempDir()
		m := f.manager(dir)
		req := workspace.Request{WorkspaceID: randomID(), Tool: "workspace_execute_shell", Command: "fixture"}
		if existing {
			if res, err := m.Execute(t.Context(), req, nil); err != nil || res.Code != "" {
				t.Fatalf("initial startup: %v %+v", err, res)
			}
			if err := m.retire(t.Context(), req.WorkspaceID, m.state.Workspaces[req.WorkspaceID]); err != nil {
				t.Fatal(err)
			}
		}
		f.mu.Lock()
		f.policyMode = "dns"
		f.mu.Unlock()
		if res, err := m.Execute(t.Context(), req, nil); err != nil || res.Code != "workspace_network_policy" {
			t.Fatalf("expected failure before user execution: %v %+v", err, res)
		}
		m = f.manager(dir)
		l := m.state.Workspaces[req.WorkspaceID]
		if err := m.maintain(t.Context(), req.WorkspaceID, l, time.Now()); err != nil {
			t.Fatal(err)
		}
		r := m.Resources()
		if r.Running != 0 || existing && (f.deletes != 0 || r.ReservedGiB != l.GiB) ||
			!existing && (f.deletes != 1 || r.ReservedGiB != 0 || f.commands != 0) {
			t.Fatalf("incorrect cleanup after startup failure: existing=%v resources=%+v", existing, r)
		}
	}
}

func TestIdleRuntimeAdmission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		concurrent int
		memory     int
		busyCode   string
	}{
		{"runtime slots", 1, 4096, "workspace_concurrency_limit"},
		{"node capacity", 4, 256, "workspace_resource_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			m := f.manager(t.TempDir())
			c := workspace.DefaultConfig()
			c.MaxConcurrent, c.MemoryMiB = tc.concurrent, 256
			if err := m.Configure(c); err != nil {
				t.Fatal(err)
			}
			m.node.MemoryTotalMiB = tc.memory
			a, b := randomID(), randomID()
			run := func(id string, emit func(workspace.Output), code string) {
				t.Helper()
				res, err := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "workspace_execute_shell", Command: "fixture"}, emit)
				if err != nil || res.Code != code {
					t.Errorf("execution: %v %+v", err, res)
				}
			}
			var once sync.Once
			run(a, func(workspace.Output) {
				once.Do(func() { run(b, nil, tc.busyCode) })
			}, "")
			if f.kills != 0 || f.creates != 1 {
				t.Fatal("replaced a busy runtime")
			}
			volume := m.state.Workspaces[a].Volume
			run(b, nil, "")
			run(a, nil, "")
			if f.kills != 2 || f.deletes != 0 || f.creates != 3 || f.mounts[volume] != 2 || m.Resources().Volumes != 2 {
				t.Fatal("idle eviction should preserve and remount the volume")
			}
		})
	}
}

func TestConcurrentAdmissionRetiresOnlyOldestIdle(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	c := workspace.DefaultConfig()
	c.MaxConcurrent, c.MemoryMiB = 2, 256
	if err := m.Configure(c); err != nil {
		t.Fatal(err)
	}
	old := &lease{ID: "test", Volume: randomID(), LastUsed: time.Now().Add(-time.Minute), Prepared: true, GiB: 1}
	recent := &lease{ID: "recent", Volume: randomID(), LastUsed: time.Now(), Prepared: true, GiB: 1}
	id := randomID()
	m.state.Workspaces[id] = old
	m.state.Workspaces[randomID()] = recent
	f.mu.Lock()
	f.sandbox = &osb.SandboxInfo{ID: old.ID, Metadata: owner(id, old),
		Status: osb.SandboxStatus{State: osb.StateStopping, Reason: "DELETING"}}
	f.mu.Unlock()
	req := workspace.Request{WorkspaceID: randomID(), Tool: "workspace_execute_shell", Command: "fixture"}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.Execute(ctx, req, nil); !errors.Is(err, context.DeadlineExceeded) || old.ID == "" || f.creates != 0 {
		t.Fatal("released a slot before Kubernetes finished termination")
	}
	f.mu.Lock()
	f.sandbox.Status = osb.SandboxStatus{State: osb.StateRunning}
	f.mu.Unlock()
	var workers sync.WaitGroup
	for range 2 {
		workers.Go(func() {
			if res, err := m.Execute(t.Context(), req, nil); err != nil || res.Code != "" {
				t.Errorf("admission: %v %+v", err, res)
			}
		})
	}
	workers.Wait()
	if old.ID != "" || recent.ID != "recent" || f.kills != 1 || f.creates != 1 || f.deletes != 0 || m.Resources().Running != 2 {
		t.Fatal("concurrent admission displaced the wrong runtimes")
	}
}

func TestConcurrentDeletesDrainDispatches(t *testing.T) {
	m := newFixture(t).manager(t.TempDir())
	var workers sync.WaitGroup
	for range 1000 {
		req := workspace.Request{WorkspaceID: randomID(), Tool: "delete"}
		done := m.Track(req)
		workers.Go(func() {
			defer done()
			if res, err := m.Execute(t.Context(), req, nil); err != nil || res.Code != "" {
				t.Errorf("idempotent deletion: %v %+v", err, res)
			}
		})
	}
	workers.Wait()
	if len(m.dispatches) != 0 {
		t.Fatalf("retained %d dispatches", len(m.dispatches))
	}
}
