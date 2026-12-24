package sshgate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// SSH's tcpip-forward reply does not include the actual bind address.
// A declaration describes the current sshd, never a permission on a key.
type ListenerPolicy struct {
	Target
	Version string `json:"version"`
}

func (s *Service) ListenerPolicies(ctx context.Context, actor *auth.User) ([]ListenerPolicy, error) {
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	targets, err := s.targets(ctx, tx, actor, 0)
	if err != nil {
		return nil, err
	}
	out := []ListenerPolicy{}
	for _, t := range targets {
		if t.ConnectionID != 0 {
			out = append(out, ListenerPolicy{Target: t, Version: t.policyVersion})
		}
	}
	return out, nil
}

type PolicyChange struct {
	ConnectionID idgen.ID `json:"connection_id"`
	Version      string   `json:"version"`
	GatewayPorts string   `json:"gateway_ports"`
}

func (s *Service) SaveListenerPolicy(ctx context.Context, actor *auth.User, session string, input PolicyChange, ticket string) error {
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mode, id := input.GatewayPorts, input.ConnectionID
	if (mode != "" && mode != "no" && mode != "clientspecified") || id <= 0 || input.Version == "" {
		return ErrInvalid
	}
	// Serialize first confirmation, revocation and changes to the pinned trust
	// version on the same SSH connection. Check the revision after locking.
	var host idgen.ID
	var binding string
	err = tx.QueryRowContext(ctx, `SELECT c.host_id,c.trust_version::text FROM ssh_connections c
 JOIN hosts h ON c.host_id=h.id WHERE c.id=$1 AND h.removed_at IS NULL FOR UPDATE OF c`, id).Scan(&host, &binding)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	var version string
	err = tx.QueryRowContext(ctx, `SELECT version::text FROM ssh_gateway_listener_policies WHERE connection_id=$1 AND binding=$2`, id, binding).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		version = binding
	} else if err != nil {
		return err
	}
	if version != input.Version {
		return ErrConflict
	}
	scope := auth.SSHListenerScope(session, id, version, mode)
	if err = s.auth.VerifySessionTicket(ctx, tx, actor.ID, session, scope, ticket); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ssh_gateway_listener_policies(connection_id,binding,gateway_ports)
 VALUES ($1,$2,$3) ON CONFLICT(connection_id) DO UPDATE SET binding=excluded.binding,gateway_ports=excluded.gateway_ports,version=gen_random_uuid()`, id, binding, mode)
	if err != nil {
		return err
	}
	detail := auth.UserAudit(actor.ID, "succeeded", "gateway_ports="+mode)
	detail.ResourceType = "ssh_connection"
	detail.HostID, detail.ConnectionID = host, id
	if err = s.auth.AuditEventInTx(ctx, tx, actor.Username, "ssh_gateway.listen.policy", fmt.Sprint(id), detail); err != nil {
		return err
	}
	return tx.Commit()
}

// Revalidate the exact confirmation, even after revocation followed by
// reconfirmation with the same mode. A changed policy requires a new bind.
func (p *peer) checkListener(ctx context.Context, t Target) error {
	if err := p.checkIdentity(ctx); err != nil {
		return err
	}
	if t.ConnectionID == 0 {
		return nil
	}
	var valid bool
	err := p.s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ssh_gateway_listener_policies
 WHERE connection_id=$1 AND binding=$2 AND version=$3 AND gateway_ports=$4 AND gateway_ports<>'')`,
		t.ConnectionID, t.Binding, t.policyVersion, t.GatewayPorts).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return authz.ErrDenied
	}
	return nil
}
