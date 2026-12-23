package memory

import (
	"context"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// HostScope constrains externally authorized memory access. An entry belongs
// to its primary machine and every explicitly associated host.
type HostScope interface {
	AllowsHost(idgen.ID) bool
}

type mcpGrant struct {
	scope HostScope
	check func(context.Context) error
}

// MCPSource binds a trusted call to its live grant. Neither the verifier nor
// the scope is part of stored memory, history, or the idempotency digest.
func MCPSource(callID string, scope HostScope, check func(context.Context) error) Source {
	return Source{Kind: "mcp", ToolCallID: callID, grant: &mcpGrant{scope: scope, check: check}}
}

const visibleHosts = ` FROM hosts h JOIN users u ON u.id=$1 AND u.enabled
WHERE h.removed_at IS NULL AND (u.role='admin' OR EXISTS(
 SELECT 1 FROM host_grants g WHERE g.user_id=u.id AND g.host_id=h.id))`

// Intersect the grant and live host permissions before pagination and before
// ranking either keyword matches or embeddings. A non-nil empty slice means
// that only entries with no associated hosts may be returned.
func (s *Service) permittedHosts(ctx context.Context, actor idgen.ID, scope HostScope) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT h.id"+visibleHosts, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0)
	for rows.Next() {
		var id idgen.ID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if scope.AllowsHost(id) {
			ids = append(ids, int64(id))
		}
	}
	return ids, rows.Err()
}

func (o ListOptions) hostFilter(args *[]any) string {
	if o.Scope == nil {
		return ""
	}
	if o.permitted == nil {
		return " AND false"
	}
	*args = append(*args, o.permitted)
	// Embedding lookup can take several seconds. readAccess already checks
	// the primary host in this query. Check related hosts here as well, before
	// a revoked entry can affect rankings or a continuation offset.
	return fmt.Sprintf(` AND (m.host_id IS NULL OR m.host_id=ANY($%[1]d::bigint[]))
 AND NOT EXISTS(SELECT 1 FROM memory_entry_hosts mh
 LEFT JOIN hosts linked ON linked.id=mh.host_id AND linked.removed_at IS NULL
 WHERE mh.entry_id=m.id AND (linked.id IS NULL OR NOT (mh.host_id=ANY($%[1]d::bigint[]))
 OR (u.role<>'admin' AND NOT EXISTS(SELECT 1 FROM host_grants g
 WHERE g.user_id=u.id AND g.host_id=mh.host_id))))`, len(*args))
}

func checkHosts(ctx context.Context, q rowQuery, actor idgen.ID, scope HostScope, hosts map[idgen.ID]bool) error {
	if scope == nil {
		return ErrDenied
	}
	if len(hosts) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(hosts))
	for host := range hosts {
		if host <= 0 || !scope.AllowsHost(host) {
			return ErrDenied
		}
		ids = append(ids, int64(host))
	}
	var count int
	if err := q.QueryRowContext(ctx, "SELECT count(*)"+visibleHosts+" AND h.id=ANY($2::bigint[])", actor, ids).Scan(&count); err != nil {
		return err
	}
	if count != len(ids) {
		return ErrDenied
	}
	return nil
}

// CheckScopedRefs revalidates both the current associations and the original
// host IDs carried by the delivered snapshot. Re-association cannot grant
// access to previously returned content.
func (s *Service) CheckScopedRefs(ctx context.Context, actor *auth.User, ids, originalHosts []idgen.ID, scope HostScope) error {
	if scope == nil {
		return ErrDenied
	}
	current, err := s.currentActor(ctx, s.db, actor, false)
	if err != nil {
		return err
	}
	hosts := make(map[idgen.ID]bool, len(originalHosts))
	for _, id := range originalHosts {
		hosts[id] = true
	}
	if len(ids) > 0 {
		pending := make(map[idgen.ID]bool, len(ids))
		values := make([]int64, 0, len(ids))
		for _, id := range ids {
			if id <= 0 {
				return ErrDenied
			}
			pending[id] = true
			values = append(values, int64(id))
		}
		rows, err := s.db.QueryContext(ctx, `SELECT m.id,COALESCE(m.host_id,0),COALESCE(mh.host_id,0)
FROM memory_entries m JOIN users u ON u.id=$1 LEFT JOIN hosts h ON h.id=m.host_id
LEFT JOIN memory_entry_hosts mh ON mh.entry_id=m.id
WHERE m.id=ANY($2::bigint[]) AND `+readAccess, current.ID, values)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, primary, related idgen.ID
			if err := rows.Scan(&id, &primary, &related); err != nil {
				return err
			}
			delete(pending, id)
			if primary != 0 {
				hosts[primary] = true
			}
			if related != 0 {
				hosts[related] = true
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(pending) != 0 {
			return ErrDenied
		}
	}
	return checkHosts(ctx, s.db, current.ID, scope, hosts)
}

// Remember the entire before/after association set until commit. Removing a
// host from an entry cannot authorize a write that was previously forbidden.
func (m *mutationTx) checkGrant(ctx context.Context, entries ...Entry) error {
	if m.source.Kind != "mcp" {
		return nil
	}
	g := m.source.grant
	if g == nil || g.check == nil || g.scope == nil || g.check(ctx) != nil {
		return ErrDenied
	}
	if m.hosts == nil {
		m.hosts = map[idgen.ID]bool{}
	}
	for _, entry := range entries {
		if entry.HostID != nil {
			m.hosts[*entry.HostID] = true
		}
		for _, host := range entry.RelatedHostIDs {
			m.hosts[host] = true
		}
	}
	return checkHosts(ctx, m.tx, m.actor.ID, g.scope, m.hosts)
}
