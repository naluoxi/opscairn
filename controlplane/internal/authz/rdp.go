package authz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// RDPTarget contains only administrator-registered connection parameters.
// Ciphertext and the revision never form part of a browser response.
type RDPTarget struct {
	ID                idgen.ID `json:"id"`
	Name              string   `json:"name"`
	Address           string   `json:"address"`
	Port              int      `json:"port"`
	Username          string   `json:"username"`
	Domain            string   `json:"domain"`
	CertificateSHA256 string   `json:"certificate_sha256"`
	SSHGatewayID      idgen.ID `json:"ssh_connection_id"`
	AgentGatewayHost  idgen.ID `json:"agent_host_id"`
	HasPassword       bool     `json:"has_password"`
	Password          []byte   `json:"-"`
	Version           string   `json:"-"`
	HostName          string   `json:"-"`
	RequireExisting   bool     `json:"-"`
}

var rdpFingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)

func NormalizeRDPTarget(t *RDPTarget) error {
	t.Address = strings.TrimSpace(t.Address)
	t.CertificateSHA256 = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(t.CertificateSHA256), ":", ""))
	if net.ParseIP(t.Address) == nil || t.Port < 1 || t.Port > 65535 || (t.CertificateSHA256 != "" && !rdpFingerprint.MatchString(t.CertificateSHA256)) {
		return ErrInvalid
	}
	for _, value := range []string{t.Username, t.Domain} {
		if !utf8.ValidString(value) || len(value) > 256 || strings.ContainsAny(value, "\x00\r\n") {
			return ErrInvalid
		}
	}
	if strings.TrimSpace(t.Username) == "" || t.SSHGatewayID < 0 || t.AgentGatewayHost < 0 || (t.SSHGatewayID != 0 && t.AgentGatewayHost != 0) {
		return ErrInvalid
	}
	return nil
}

func (s *Service) RDPTarget(ctx context.Context, host idgen.ID, connection ...idgen.ID) (RDPTarget, error) {
	id := desktopID(host, connection)
	var t RDPTarget
	err := s.db.QueryRowContext(ctx, `SELECT d.id,d.name,d.address,d.port,d.username,d.domain,d.certificate_sha256,
COALESCE(d.ssh_gateway_id,0),COALESCE(d.agent_gateway_host_id,0),d.password_ciphertext,d.version::text,h.name
FROM rdp_desktops d JOIN hosts h ON h.id=d.host_id WHERE d.host_id=$1 AND d.id=$2 AND h.removed_at IS NULL`, host, id).Scan(
		&t.ID, &t.Name, &t.Address, &t.Port, &t.Username, &t.Domain, &t.CertificateSHA256, &t.SSHGatewayID, &t.AgentGatewayHost, &t.Password, &t.Version, &t.HostName)
	if errors.Is(err, sql.ErrNoRows) {
		return RDPTarget{}, ErrNotFound
	}
	t.HasPassword = len(t.Password) > 0
	return t, err
}

func (s *Service) SetRDPTarget(ctx context.Context, actor *auth.User, host idgen.ID, t *RDPTarget, encrypted []byte, connection ...idgen.ID) error {
	id := desktopID(host, connection)
	if t != nil {
		var err error
		t.Name, err = desktopName(t.Name, "RDP")
		if err != nil {
			return err
		}
		if err := NormalizeRDPTarget(t); err != nil {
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
	if t != nil && t.RequireExisting {
		var existing idgen.ID
		err := tx.QueryRowContext(ctx, "SELECT id FROM rdp_desktops WHERE host_id=$1 AND id=$2 FOR UPDATE", host, id).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
	}

	detail := auth.AuditDetail{ActorID: actor.ID, ActorType: "user", HostID: host, ConnectionID: id, HostName: name,
		ResourceType: "asset", ResourceName: name, Outcome: "succeeded"}
	action := "rdp.target.remove"
	if t == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM rdp_desktops WHERE host_id=$1 AND id=$2", host, id)
	} else {
		var previous RDPTarget
		readErr := tx.QueryRowContext(ctx, `SELECT address,port,certificate_sha256,COALESCE(ssh_gateway_id,0),COALESCE(agent_gateway_host_id,0)
FROM rdp_desktops WHERE host_id=$1 AND id=$2 FOR UPDATE`, host, id).Scan(&previous.Address, &previous.Port, &previous.CertificateSHA256, &previous.SSHGatewayID, &previous.AgentGatewayHost)
		if readErr != nil && !errors.Is(readErr, sql.ErrNoRows) {
			return readErr
		}
		if readErr == nil {
			if previous.Address == t.Address && previous.Port == t.Port {
				if t.CertificateSHA256 != "" && t.CertificateSHA256 != previous.CertificateSHA256 {
					return ErrInvalid
				}
				t.CertificateSHA256 = previous.CertificateSHA256
			} else {
				t.CertificateSHA256 = ""
			}
		}
		if err := validateDesktopGateway(ctx, tx, t.SSHGatewayID, t.AgentGatewayHost); err != nil {
			return err
		}
		if len(encrypted) == 0 {
			err = tx.QueryRowContext(ctx, `SELECT password_ciphertext FROM rdp_desktops
WHERE host_id=$1 AND address=$2 AND port=$3 AND username=$4 AND domain=$5 AND id=$6`, host, t.Address, t.Port, t.Username, t.Domain, id).Scan(&encrypted)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalid
			}
			if err != nil {
				return err
			}
		} else {
			detail.ChangedFields = []string{"password"}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO rdp_desktops(host_id,address,port,username,domain,certificate_sha256,
ssh_gateway_id,agent_gateway_host_id,password_ciphertext,version,id,name) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7::bigint,0),NULLIF($8::bigint,0),$9,$10,$11,$12)
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name,address=EXCLUDED.address,port=EXCLUDED.port,username=EXCLUDED.username,
domain=EXCLUDED.domain,certificate_sha256=EXCLUDED.certificate_sha256,ssh_gateway_id=EXCLUDED.ssh_gateway_id,
agent_gateway_host_id=EXCLUDED.agent_gateway_host_id,password_ciphertext=EXCLUDED.password_ciphertext,version=EXCLUDED.version WHERE rdp_desktops.host_id=EXCLUDED.host_id`,
			host, t.Address, t.Port, t.Username, t.Domain, t.CertificateSHA256, t.SSHGatewayID, t.AgentGatewayHost, encrypted, uuid.NewString(), id, t.Name)
		action = "rdp.target.save"
		detail.ConnectionName = t.Name
		detail.ResourceContext = fmt.Sprintf("RDP · %s:%d", t.Address, t.Port)
	}
	if err != nil {
		return err
	}
	if id == host {
		if err := syncLegacyDesktopGrant(ctx, tx, "rdp", host, t == nil); err != nil {
			return err
		}
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, fmt.Sprint(host), detail); err != nil {
		return err
	}
	return tx.Commit()
}

func validateDesktopGateway(ctx context.Context, tx *sql.Tx, ssh, agent idgen.ID) error {
	if ssh == 0 && agent == 0 {
		return nil
	}
	var valid bool
	var err error
	if ssh != 0 {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ssh_connections c JOIN hosts h ON h.id=c.host_id WHERE c.id=$1 AND h.removed_at IS NULL
AND NOT EXISTS(SELECT 1 FROM gateway_paths p WHERE p.ssh_target_id=c.id))`, ssh).Scan(&valid)
	} else {
		err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agents a JOIN hosts h ON h.id=a.host_id WHERE a.host_id=$1 AND a.revoked_at IS NULL AND h.removed_at IS NULL)", agent).Scan(&valid)
	}
	if err != nil {
		return err
	}
	if !valid {
		return ErrInvalid
	}
	return nil
}
