package runtime

import (
	"context"
	"encoding/json"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
)

func staleVolume() workspace.Result {
	return failure("changed", "Workspace changed, refresh before retrying")
}

// Inventory never acquires a sandbox, renews its lease or creates storage.
func (m *Manager) inventory(ctx context.Context, r workspace.Request) workspace.Result {
	if len(r.IDs) == 0 || len(r.IDs) > 100 {
		return failure("invalid_request", "Invalid inventory size")
	}
	items := make([]workspace.Volume, 0, len(r.IDs))
	ids := make([]string, 0, len(r.IDs))
	m.mu.Lock()
	docker := m.docker
	for _, id := range r.IDs {
		l := m.state.Workspaces[id]
		if l == nil || !l.Prepared {
			continue
		}
		v := workspace.Volume{
			WorkspaceID: id, Instance: l.Instance, Revision: l.Revision,
			GiB: l.GiB, Sparse: l.Sparse, Pinned: l.Pinned,
			Running: l.ID != "" || l.Provisioning, Active: l.active,
			Deleting: l.Deleting, LastUsed: l.LastUsed,
		}
		if days := m.state.Config.RetentionDays; days > 0 && !l.Pinned && l.active == 0 && !l.Deleting {
			end := l.LastUsed.Add(time.Duration(days) * 24 * time.Hour)
			v.Expires = &end
		}
		items = append(items, v)
		ids = append(ids, l.Volume)
	}
	m.mu.Unlock()
	if docker && len(ids) > 0 {
		if s, err := m.volumeRequest(ctx, map[string]any{"action": "usage", "ids": ids}); err == nil {
			for i, key := range ids {
				if n, ok := s.Usage[key]; ok {
					items[i].Allocated = &n
				}
			}
		}
	}
	data, _ := json.Marshal(items)
	return workspace.Result{Value: data}
}

// A manual delete must reject busy leases before committing deletion intent.
// "delete" is reserved for detached conversations and can drain active work.
func (m *Manager) manage(ctx context.Context, r workspace.Request) workspace.Result {
	m.mu.Lock()
	id := r.WorkspaceID
	l := m.state.Workspaces[id]
	if l == nil || !l.Prepared || l.Deleting || l.Instance != r.Instance || l.Revision != r.Revision || ctx.Err() != nil {
		m.mu.Unlock()
		return staleVolume()
	}
	pin := r.Tool == "pin" || r.Tool == "unpin"
	dispatch := m.dispatches[id]
	busy := l.active != 0 || dispatch != nil && dispatch.count > 1
	if (!pin && busy) || !l.gate.TryLock() {
		m.mu.Unlock()
		return failure("busy", "Workspace is busy")
	}
	defer l.gate.Unlock()
	if pin {
		defer m.mu.Unlock()
		if l.Pinned == (r.Tool == "pin") {
			return staleVolume()
		}
		last, revision := l.LastUsed, l.Revision
		l.Pinned = !l.Pinned
		l.Revision = randomID()
		if !l.Pinned {
			l.LastUsed = time.Now()
		}
		if m.saveLocked() != nil {
			l.Pinned, l.LastUsed, l.Revision = !l.Pinned, last, revision
			return failure("storage_unavailable", "Cannot persist pin")
		}
		return workspace.Result{}
	}
	if r.Tool == "release" {
		m.mu.Unlock()
		if m.retireIdle(ctx, id, l) != nil {
			return failure("release_pending", "Check runtime status")
		}
		return workspace.Result{}
	}
	if l.Pinned != (r.Tool == "remove_pinned") {
		m.mu.Unlock()
		return staleVolume()
	}
	if m.removeLocked(ctx, id, l, true) != nil {
		// Only acknowledge pending cleanup once the intent survives a restart.
		if !l.Deleting {
			return failure("storage_unavailable", "Cannot persist workspace deletion")
		}
		return failure("cleanup_pending", "Workspace deletion pending")
	}
	return workspace.Result{}
}
