package sshgate

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Target identifies one terminal. The connection number is stable across
// Agent re-enrollment but Binding changes with the actual remote identity.
type Target struct {
	ReverseAvailable bool   `json:"reverse_available"`
	GatewayPorts     string `json:"gateway_ports,omitempty"`
	policyVersion    string
	ForwardAvailable bool     `json:"forward_available"`
	ExecAvailable    bool     `json:"exec_available"`
	SFTPAvailable    bool     `json:"sftp_available"`
	HostID           idgen.ID `json:"host_id"`
	HostName         string   `json:"host_name"`
	HostNumber       string   `json:"host_number"`
	ConnectionNumber string   `json:"connection_number"`
	Transport        string   `json:"transport"`
	ConnectionID     idgen.ID `json:"connection_id,omitempty"`
	ConnectionName   string   `json:"connection_name,omitempty"`
	RemoteUser       string   `json:"remote_user,omitempty"`
	Login            string   `json:"login"`
	Availability     string   `json:"availability"`
	Binding          string   `json:"-"`
	Host             int64    `json:"-"`
	Number           int64    `json:"-"`
}

// Targets projects the existing Agent and per-SSH terminal grants in one
// read. Offline routes and ambiguous Agent bindings still count for selection.
// A route must pass the regular terminal authorization check again at use.
func (s *Service) Targets(ctx context.Context, actor *auth.User, host idgen.ID) ([]Target, error) {
	return s.targets(ctx, s.db, actor, host)
}

type targetQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Service) targets(ctx context.Context, q targetQuery, actor *auth.User, host idgen.ID) ([]Target, error) {
	if actor == nil || actor.ID <= 0 || host < 0 {
		return nil, authz.ErrDenied
	}
	rows, err := q.QueryContext(ctx, `SELECT u.username,t.host_id,t.host_name,t.access_number,t.connection_number,
 coalesce(t.ssh_connection_id,0),coalesce(t.connection_name,''),coalesce(t.remote_user,''),coalesce(t.binding,''),coalesce(p.gateway_ports,''),coalesce(p.version::text,t.binding,'')
 FROM users u CROSS JOIN ssh_access_targets t
 LEFT JOIN ssh_gateway_listener_policies p ON p.connection_id=t.ssh_connection_id AND p.binding::text=t.binding
 LEFT JOIN host_grants h ON h.user_id=u.id AND h.host_id=t.host_id
 WHERE u.id=$1 AND u.enabled AND u.ssh_access_enabled AND u.removed_at IS NULL AND ($2::bigint=0 OR t.host_id=$2)
 AND (u.role='admin' OR CASE WHEN t.ssh_connection_id IS NULL THEN h.agent_terminal
 ELSE EXISTS(SELECT 1 FROM ssh_connection_grants c WHERE c.user_id=u.id
 AND c.host_id=t.host_id AND c.connection_id=t.ssh_connection_id) END)
 ORDER BY t.access_number,t.connection_number`, actor.ID, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Target{}
	for rows.Next() {
		var t Target
		var username string
		if err := rows.Scan(&username, &t.HostID, &t.HostName, &t.Host, &t.Number, &t.ConnectionID, &t.ConnectionName, &t.RemoteUser, &t.Binding, &t.GatewayPorts, &t.policyVersion); err != nil {
			return nil, err
		}
		t.Transport = "agent"
		if t.ConnectionID != 0 {
			t.Transport = "ssh"
		}
		t.HostNumber = fmt.Sprintf("%03d", t.Host)
		t.ConnectionNumber = fmt.Sprintf("%02d", t.Number)
		t.Login = Login{Username: username, Host: t.Host, Connection: t.Number}.String()
		t.Availability = s.availability(t)
		if t.ConnectionID != 0 && t.Binding != "" {
			// A saved account advertises the gateway's capabilities. The
			// remote sshd may still restrict the requested operation.
			t.ForwardAvailable, t.ExecAvailable, t.SFTPAvailable = true, true, true
			t.ReverseAvailable = t.GatewayPorts != ""
		} else if t.ConnectionID == 0 && t.Binding != "" && s.runtime != nil && s.runtime.hub != nil {
			hub := s.runtime.hub
			t.ForwardAvailable = hub.SupportsTunnelHalfClose(t.Binding)
			t.ReverseAvailable = hub.SupportsReverseTunnel(t.Binding)
			t.ExecAvailable = hub.SupportsSSHExec(t.Binding)
			t.SFTPAvailable = hub.SupportsSFTP(t.Binding)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CheckTarget rechecks both the live account permission and the identity
// selected earlier. The same connection number can have a new binding.
func (s *Service) CheckTarget(ctx context.Context, actor *auth.User, t Target) error {
	if t.HostID <= 0 || t.Number <= 0 || t.Binding == "" {
		return authz.ErrDenied
	}
	var ok bool
	var err error
	if t.ConnectionID != 0 {
		ok, err = s.access.CanUseSSH(ctx, actor, t.HostID, t.ConnectionID)
	} else {
		ok, err = s.access.CanPerformHost(ctx, actor, t.HostID, authz.AgentTerminal)
	}
	if err != nil {
		return err
	}
	if !ok {
		return authz.ErrDenied
	}
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ssh_access_targets
 WHERE host_id=$1 AND connection_number=$2 AND coalesce(ssh_connection_id,0)=$3 AND binding=$4
 AND EXISTS (SELECT 1 FROM users WHERE id=$5 AND ssh_access_enabled))`,
		t.HostID, t.Number, t.ConnectionID, t.Binding, actor.ID).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return authz.ErrDenied
	}
	return nil
}
