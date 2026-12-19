package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type GatewayDependency struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Connection string `json:"connection,omitempty"`
}

type GatewayDependenciesError struct {
	Items []GatewayDependency
}

func (e *GatewayDependenciesError) Error() string {
	return "资产仍被其他连接用作网关"
}

func (s *Store) RemoveHost(ctx context.Context, actor *auth.User, host idgen.ID) ([]string, error) {
	if s.manager == nil {
		return nil, authz.ErrDenied
	}
	var agents []string
	err := s.manager.RemoveHostAccess(host, func() error {
		var err error
		agents, err = s.removeHost(ctx, actor, host)
		return err
	})
	return agents, err
}

func (s *Store) removeHost(ctx context.Context, actor *auth.User, host idgen.ID) ([]string, error) {
	tx, err := s.adminTx(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var name string
	var removed bool
	if err := tx.QueryRowContext(ctx, "SELECT name,removed_at IS NOT NULL FROM hosts WHERE id=$1 FOR UPDATE", host).Scan(&name, &removed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if removed {
		return nil, tx.Commit()
	}
	// Serialize with gateway writes. The management lock also covers VNC and RDP settings.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(140017056)"); err != nil {
		return nil, err
	}
	dependencies, err := hostGatewayDependencies(ctx, tx, host)
	if err != nil {
		return nil, err
	}
	if len(dependencies) > 0 {
		return nil, &GatewayDependenciesError{Items: dependencies}
	}

	rows, err := tx.QueryContext(ctx, `UPDATE agents SET revoked_at=clock_timestamp(),updated_at=clock_timestamp()
WHERE host_id=$1 AND revoked_at IS NULL RETURNING id`, host)
	if err != nil {
		return nil, err
	}
	var agents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		agents = append(agents, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE enrollment_tokens SET revoked_at=now()
WHERE host_id=$1 AND used_at IS NULL AND revoked_at IS NULL`, host); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE hosts SET removed_at=now(),group_id=NULL WHERE id=$1", host); err != nil {
		return nil, err
	}
	detail := auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded",
		ResourceType: "asset", ResourceName: name, HostID: host, HostName: name,
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "asset.remove", fmt.Sprint(host), detail); err != nil {
		return nil, err
	}
	err = tx.Commit()
	if err == nil {
		for _, id := range agents {
			s.RetireMetrics(id)
		}
	}
	s.MonitorInventoryChanged()
	return agents, err
}

func hostGatewayDependencies(ctx context.Context, tx *sql.Tx, host idgen.ID) ([]GatewayDependency, error) {
	rows, err := tx.QueryContext(ctx, `WITH ssh_gateways AS (
    SELECT id FROM ssh_connections WHERE host_id=$1
)
SELECT 'ssh',h.name,c.name FROM gateway_paths p JOIN ssh_connections c ON c.id=p.ssh_target_id
JOIN hosts h ON h.id=c.host_id
WHERE h.id<>$1 AND h.removed_at IS NULL
AND (p.agent_gateway_host_id=$1 OR p.ssh_gateway_id IN (SELECT id FROM ssh_gateways))
UNION ALL
SELECT 'database',d.name,'' FROM gateway_paths p JOIN database_connections d ON d.id=p.database_target_id
WHERE NOT d.archived AND (p.agent_gateway_host_id=$1 OR p.ssh_gateway_id IN (SELECT id FROM ssh_gateways))
UNION ALL
SELECT 'vnc',h.name,d.name FROM vnc_desktops d JOIN hosts h ON h.id=d.host_id
WHERE h.id<>$1 AND h.removed_at IS NULL
AND (d.agent_gateway_host_id=$1 OR d.ssh_gateway_id IN (SELECT id FROM ssh_gateways))
UNION ALL
SELECT 'rdp',h.name,d.name FROM rdp_desktops d JOIN hosts h ON h.id=d.host_id
WHERE h.id<>$1 AND h.removed_at IS NULL
AND (d.agent_gateway_host_id=$1 OR d.ssh_gateway_id IN (SELECT id FROM ssh_gateways))
ORDER BY 1,2,3`, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dependencies []GatewayDependency
	for rows.Next() {
		var item GatewayDependency
		if err := rows.Scan(&item.Kind, &item.Name, &item.Connection); err != nil {
			return nil, err
		}
		dependencies = append(dependencies, item)
	}
	return dependencies, rows.Err()
}
