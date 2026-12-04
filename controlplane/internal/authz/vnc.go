package authz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type VNCTarget struct {
	ID               idgen.ID `json:"id"`
	Name             string   `json:"name"`
	Address          string   `json:"address"`
	Port             int      `json:"port"`
	SSHGatewayID     idgen.ID `json:"ssh_connection_id"`
	AgentGatewayHost idgen.ID `json:"agent_host_id"`
	HasPassword      bool     `json:"has_password"`
	Version          string   `json:"-"`
	HostName         string   `json:"-"`
	RequireExisting  bool     `json:"-"`
}

func (t *VNCTarget) normalize() error {
	t.Address = strings.TrimSpace(t.Address)
	if net.ParseIP(t.Address) == nil || t.Port < 1 || t.Port > 65535 ||
		t.SSHGatewayID < 0 || t.AgentGatewayHost < 0 || (t.SSHGatewayID != 0 && t.AgentGatewayHost != 0) {
		return ErrInvalid
	}
	return nil
}

func (s *Service) VNCTarget(ctx context.Context, host idgen.ID, connection ...idgen.ID) (VNCTarget, error) {
	id := desktopID(host, connection)
	var target VNCTarget
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(d.id,0),COALESCE(d.name,''),COALESCE(d.address,''),COALESCE(d.port,0),
COALESCE(d.ssh_gateway_id,0),COALESCE(d.agent_gateway_host_id,0),
d.password_ciphertext IS NOT NULL,COALESCE(d.version::text,''),h.name
FROM hosts h LEFT JOIN vnc_desktops d ON d.host_id=h.id AND d.id=$2 WHERE h.id=$1 AND h.removed_at IS NULL`, host, id).
		Scan(&target.ID, &target.Name, &target.Address, &target.Port, &target.SSHGatewayID, &target.AgentGatewayHost,
			&target.HasPassword, &target.Version, &target.HostName)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return target, err
}

func (s *Service) VNCTargetSecret(ctx context.Context, host idgen.ID, version string, connection ...idgen.ID) ([]byte, error) {
	var encrypted []byte
	err := s.db.QueryRowContext(ctx, "SELECT password_ciphertext FROM vnc_desktops WHERE host_id=$1 AND version=$2 AND id=$3 AND password_ciphertext IS NOT NULL", host, version, desktopID(host, connection)).Scan(&encrypted)
	return encrypted, err
}

func (s *Service) SetVNCTarget(ctx context.Context, actor *auth.User, host idgen.ID, target *VNCTarget, updatePassword bool, encrypted []byte, connection ...idgen.ID) error {
	id := desktopID(host, connection)
	if target != nil {
		var err error
		target.Name, err = desktopName(target.Name, "VNC")
		if err != nil {
			return err
		}
		if err := target.normalize(); err != nil {
			return err
		}
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR SHARE", host).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	if target != nil && target.RequireExisting {
		var existing idgen.ID
		err := tx.QueryRowContext(ctx, "SELECT id FROM vnc_desktops WHERE host_id=$1 AND id=$2 FOR UPDATE", host, id).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
	}

	detail := auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded",
		HostID: host, ConnectionID: id, HostName: name, ResourceType: "asset", ResourceName: name,
	}
	action := "vnc.target.remove"
	if target == nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM vnc_desktops WHERE host_id=$1 AND id=$2", host, id); err != nil {
			return err
		}
	} else {
		if err := validateDesktopGateway(ctx, tx, target.SSHGatewayID, target.AgentGatewayHost); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO vnc_desktops
(host_id,address,port,ssh_gateway_id,agent_gateway_host_id,version,password_ciphertext,id,name)
VALUES($1,$2,$3,NULLIF($4::bigint,0),NULLIF($5::bigint,0),$6,$7,$9,$10)
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name,address=EXCLUDED.address,port=EXCLUDED.port,
ssh_gateway_id=EXCLUDED.ssh_gateway_id,agent_gateway_host_id=EXCLUDED.agent_gateway_host_id,
version=EXCLUDED.version,
password_ciphertext=CASE WHEN NOT $8 AND
    (vnc_desktops.address,vnc_desktops.port,vnc_desktops.ssh_gateway_id,vnc_desktops.agent_gateway_host_id)
    IS NOT DISTINCT FROM (EXCLUDED.address,EXCLUDED.port,EXCLUDED.ssh_gateway_id,EXCLUDED.agent_gateway_host_id)
    THEN vnc_desktops.password_ciphertext ELSE EXCLUDED.password_ciphertext END
WHERE vnc_desktops.host_id=EXCLUDED.host_id AND (vnc_desktops.name<>EXCLUDED.name OR (vnc_desktops.address,vnc_desktops.port,vnc_desktops.ssh_gateway_id,vnc_desktops.agent_gateway_host_id)
    IS DISTINCT FROM (EXCLUDED.address,EXCLUDED.port,EXCLUDED.ssh_gateway_id,EXCLUDED.agent_gateway_host_id)
    OR ($8 AND (EXCLUDED.password_ciphertext IS NOT NULL OR vnc_desktops.password_ciphertext IS NOT NULL)))`,
			host, target.Address, target.Port, target.SSHGatewayID, target.AgentGatewayHost,
			uuid.NewString(), encrypted, updatePassword, id, target.Name)
		if err != nil {
			return err
		}
		action = "vnc.target.save"
		detail.ConnectionName = target.Name
		if updatePassword {
			detail.ChangedFields = []string{"password"}
		}
		detail.ResourceContext = "VNC · " + net.JoinHostPort(target.Address, fmt.Sprint(target.Port))
	}
	if id == host {
		if err := syncLegacyDesktopGrant(ctx, tx, "vnc", host, target == nil); err != nil {
			return err
		}
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, fmt.Sprint(host), detail); err != nil {
		return err
	}
	return tx.Commit()
}
