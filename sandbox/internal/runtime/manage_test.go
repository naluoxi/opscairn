package runtime

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestManualDeletionWaitsForPodAndRequiresDurableIntent(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	m := f.manager(dir)
	id := randomID()
	task := workspace.Request{WorkspaceID: id, Tool: "workspace_execute_shell", Command: "fixture"}
	if result, err := m.Execute(t.Context(), task, nil); err != nil || result.Code != "" {
		t.Fatal("create", result.Code, err)
	}
	l := m.state.Workspaces[id]
	l.Pinned = true
	req := workspace.Request{WorkspaceID: id, Instance: l.Instance, Revision: l.Revision, Tool: "remove_pinned"}
	path := m.path
	m.path = filepath.Join(dir, "missing", "workspaces.json")
	if r, _ := m.Execute(t.Context(), req, nil); r.Code != "workspace_storage_unavailable" || l.Deleting || f.kills != 0 {
		t.Fatal("acknowledged deletion despite journal failure", r.Code)
	}
	m.path = path
	f.mu.Lock()
	f.finalizeAfterPoll = true
	f.failDelete = true
	f.mu.Unlock()
	if r, _ := m.Execute(t.Context(), req, nil); r.Code != "workspace_cleanup_pending" || l.ID != "" || f.kills != 1 {
		t.Fatal("did not finish Pod termination before PVC cleanup", r.Code)
	}
	m = f.manager(dir)
	f.mu.Lock()
	f.failDelete = false
	f.mu.Unlock()
	l = m.state.Workspaces[id]
	if !l.Deleting || m.maintain(t.Context(), id, l, time.Now()) != nil || f.deletes != 1 || f.kills != 1 {
		t.Fatal("lost cleanup or repeated Pod deletion after restart")
	}
}

func TestManagedVolumeLifecycle(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	m := f.manager(dir)
	c := workspace.DefaultConfig()
	c.Sparse = true
	c.RetentionDays = 1
	if err := m.Configure(c); err != nil {
		t.Fatal(err)
	}
	id := randomID()
	call := func(req workspace.Request, want string) workspace.Result {
		t.Helper()
		req.WorkspaceID = id
		done := m.Track(req)
		defer done()
		res, err := m.Execute(t.Context(), req, nil)
		if err != nil || res.Code != want {
			t.Fatalf("%s: got %s %v want %s", req.Tool, res.Code, err, want)
		}
		return res
	}
	list := func(count int) workspace.Volume {
		t.Helper()
		res := call(workspace.Request{Tool: "inventory", IDs: []string{id, randomID()}}, "")
		var items []workspace.Volume
		if json.Unmarshal(res.Value, &items) != nil || len(items) != count {
			t.Fatalf("bad inventory %s", res.Value)
		}
		if count > 0 {
			return items[0]
		}
		return workspace.Volume{}
	}
	action := func(v workspace.Volume, tool, want string) {
		t.Helper()
		call(workspace.Request{Tool: tool, Instance: v.Instance, Revision: v.Revision}, want)
	}
	list(0)
	if f.creates != 0 {
		t.Fatal("inventory created a container")
	}
	task := workspace.Request{Tool: "workspace_execute_shell", Command: "fixture"}
	m.node.DiskUsedMiB = m.node.DiskTotalMiB - 128
	call(task, "workspace_disk_limit")
	m.node.DiskUsedMiB = 512
	call(task, "")
	v := list(1)
	if !v.Sparse || !v.Running || v.Expires == nil || v.Allocated == nil || *v.Allocated != 1234 {
		t.Fatal("missing metadata")
	}
	l := m.state.Workspaces[id]
	l.active++
	action(v, "release", "workspace_busy")
	action(v, "remove", "workspace_busy")
	l.active--
	if l.Deleting {
		t.Fatal("busy volume scheduled for deletion")
	}
	action(v, "pin", "")
	action(v, "remove", "workspace_changed")
	pinned := list(1)
	if !pinned.Pinned || pinned.Expires != nil {
		t.Fatal("pin")
	}
	action(pinned, "remove", "workspace_changed")
	action(pinned, "release", "")
	if list(1).Running || f.kills != 1 || f.deletes != 0 {
		t.Fatal("release")
	}
	m = f.manager(dir)
	c.Sparse = false
	if err := m.Configure(c); err != nil {
		t.Fatal(err)
	}
	l = m.state.Workspaces[id]
	l.LastUsed = time.Now().Add(-72 * time.Hour)
	if err := m.maintain(t.Context(), id, l, time.Now()); err != nil || f.deletes != 0 || !list(1).Sparse {
		t.Fatal("restart lost pin or mode")
	}
	action(list(1), "unpin", "")
	if list(1).Expires == nil || m.expiredLocked(l, time.Now()) {
		t.Fatal("unpin grace period")
	}
	stale := list(1)
	call(task, "")
	action(stale, "remove", "workspace_changed")
	action(list(1), "remove", "")
	list(0)
	call(workspace.Request{Tool: "browse", Instance: stale.Instance}, "workspace_changed")
	list(0)
	call(task, "")
	if list(1).Sparse || list(1).Instance == stale.Instance {
		t.Fatal("volume not replaced")
	}
	action(stale, "remove", "workspace_changed")
	action(list(1), "pin", "")
	action(list(1), "remove_pinned", "")
	list(0)
}
