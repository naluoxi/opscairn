package authz

import (
	"context"
	"database/sql"
	"slices"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type grantAuditSnapshot struct {
	name        string
	permissions []string
}

func hostGrantPermissions(grant Grant) []string {
	permissions := []string{"visible"}
	if grant.AgentTerminal {
		permissions = append(permissions, "agent_terminal")
	}
	if grant.SSHTerminal {
		permissions = append(permissions, "ssh_terminal")
	}
	if grant.VNCDesktop {
		permissions = append(permissions, "vnc_desktop")
	}
	if grant.RDPDesktop {
		permissions = append(permissions, "rdp_desktop")
	}
	if grant.DockerView {
		permissions = append(permissions, "docker_view")
	}
	if grant.DockerLogs {
		permissions = append(permissions, "docker_logs")
	}
	if grant.DockerControl {
		permissions = append(permissions, "docker_control")
	}
	return permissions
}

func databaseGrantPermissions(execute bool) []string {
	permissions := []string{"visible"}
	if execute {
		permissions = append(permissions, "execute_sql")
	}
	return permissions
}

// Names and permissions were read under the business transaction. Reading an
// audit event never needs to resolve current resources, including removed grants.
func grantAuditChanges(kind string, before, after map[idgen.ID]grantAuditSnapshot) []auth.AuditRelatedResource {
	ids := make([]idgen.ID, 0, len(before)+len(after))
	for id := range before {
		ids = append(ids, id)
	}
	for id := range after {
		if _, exists := before[id]; !exists {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var changes []auth.AuditRelatedResource
	for _, id := range ids {
		old, had := before[id]
		next, has := after[id]
		if had && has && slices.Equal(old.permissions, next.permissions) {
			continue
		}
		resource := auth.AuditRelatedResource{ResourceType: kind, ResourceID: id}
		switch {
		case !had:
			resource.ResourceName, resource.ChangeKind, resource.Permissions = next.name, "granted", next.permissions
		case !has:
			resource.ResourceName, resource.ChangeKind, resource.PreviousPermissions = old.name, "revoked", old.permissions
		default:
			resource.ResourceName, resource.ChangeKind = next.name, "updated"
			resource.Permissions, resource.PreviousPermissions = next.permissions, old.permissions
		}
		changes = append(changes, resource)
	}
	return changes
}

func sshGrantAuditSnapshots(ctx context.Context, tx *sql.Tx, user, host idgen.ID) (map[idgen.ID]grantAuditSnapshot, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.id,c.name
FROM ssh_connection_grants g JOIN ssh_connections c ON c.id=g.connection_id
WHERE g.user_id=$1 AND ($2::bigint=0 OR g.host_id=$2) FOR SHARE OF c`, user, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	snapshots := map[idgen.ID]grantAuditSnapshot{}
	for rows.Next() {
		var id idgen.ID
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		snapshots[id] = grantAuditSnapshot{name, []string{"ssh_terminal"}}
	}
	return snapshots, rows.Err()
}

func desktopGrantAuditSnapshots(ctx context.Context, tx *sql.Tx, user, host idgen.ID) (map[string]map[idgen.ID]grantAuditSnapshot, error) {
	rows, err := tx.QueryContext(ctx, `SELECT 'vnc',d.id,d.name FROM vnc_connection_grants g
JOIN vnc_desktops d ON d.id=g.connection_id JOIN hosts h ON h.id=g.host_id
WHERE g.user_id=$1 AND ($2::bigint=0 OR g.host_id=$2) AND h.removed_at IS NULL
UNION ALL
SELECT 'rdp',d.id,d.name FROM rdp_connection_grants g
JOIN rdp_desktops d ON d.id=g.connection_id JOIN hosts h ON h.id=g.host_id
WHERE g.user_id=$1 AND ($2::bigint=0 OR g.host_id=$2) AND h.removed_at IS NULL`, user, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]map[idgen.ID]grantAuditSnapshot{"vnc": {}, "rdp": {}}
	for rows.Next() {
		var protocol, name string
		var id idgen.ID
		if err := rows.Scan(&protocol, &id, &name); err != nil {
			return nil, err
		}
		result[protocol][id] = grantAuditSnapshot{name, []string{protocol + "_desktop"}}
	}
	return result, rows.Err()
}

func desktopGrantAuditChanges(ctx context.Context, tx *sql.Tx, user, host idgen.ID, before map[string]map[idgen.ID]grantAuditSnapshot) ([]auth.AuditRelatedResource, error) {
	after, err := desktopGrantAuditSnapshots(ctx, tx, user, host)
	if err != nil {
		return nil, err
	}
	return append(grantAuditChanges("rdp_connection", before["rdp"], after["rdp"]),
		grantAuditChanges("vnc_connection", before["vnc"], after["vnc"])...), nil
}
