package sshgate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type ListenAddress struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
}

type Session struct {
	Listeners        []ListenAddress `json:"listeners,omitempty"`
	ID               string          `json:"id"`
	Username         string          `json:"username"`
	SourceIP         string          `json:"source_ip"`
	Method           string          `json:"method"`
	Fingerprint      string          `json:"fingerprint,omitempty"`
	HostNumber       string          `json:"host_number,omitempty"`
	HostName         string          `json:"host_name,omitempty"`
	ConnectionNumber string          `json:"connection_number,omitempty"`
	Transport        string          `json:"transport,omitempty"`
	RemoteUser       string          `json:"remote_user,omitempty"`
	ConnectedAt      time.Time       `json:"connected_at"`
}

func (s *Service) Sessions(ctx context.Context, actor *auth.User, all bool) ([]Session, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, authz.ErrDenied
	}
	if all {
		tx, err := s.access.AdminTransaction(ctx, actor)
		if err != nil {
			return nil, err
		}
		tx.Rollback()
	}
	rows, err := s.db.QueryContext(ctx, `SELECT g.id::text,u.username,host(g.source_ip),g.method,g.fingerprint,g.connected_at,
 coalesce(t.access_number,0),coalesce(t.host_name,''),coalesce(t.connection_number,0),
 CASE WHEN t.host_id IS NULL THEN '' WHEN t.ssh_connection_id IS NULL THEN 'agent' ELSE 'ssh' END,coalesce(t.remote_user,''),
 (SELECT json_agg(json_build_object('address',host(l.address),'port',l.port) ORDER BY l.address,l.port)
 FROM ssh_gateway_listeners l WHERE l.session_id=g.id)
 FROM ssh_gateway_sessions g JOIN users u ON u.id=g.user_id
 JOIN users viewer ON viewer.id=$1 AND viewer.enabled AND viewer.removed_at IS NULL
 LEFT JOIN ssh_access_targets t ON t.host_id=g.host_id AND t.connection_number=g.connection_number AND t.binding=g.binding
 WHERE (g.user_id=$1 OR ($2 AND viewer.role='admin')) AND g.lease_until>clock_timestamp()
 ORDER BY g.connected_at DESC`, actor.ID, all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var row Session
		var host, number int64
		var listeners []byte
		if err := rows.Scan(&row.ID, &row.Username, &row.SourceIP, &row.Method, &row.Fingerprint, &row.ConnectedAt, &host, &row.HostName, &number, &row.Transport, &row.RemoteUser, &listeners); err != nil {
			return nil, err
		}
		if len(listeners) != 0 {
			if err := json.Unmarshal(listeners, &row.Listeners); err != nil {
				return nil, err
			}
		}
		if host != 0 {
			row.HostNumber = fmt.Sprintf("%03d", host)
			row.ConnectionNumber = fmt.Sprintf("%02d", number)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *Service) Disconnect(ctx context.Context, actor *auth.User, id string) error {
	if actor == nil || actor.ID <= 0 {
		return authz.ErrDenied
	}
	parsed, err := uuid.Parse(id)
	if err != nil || id != parsed.String() {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var user idgen.ID
	err = tx.QueryRowContext(ctx, `DELETE FROM ssh_gateway_sessions g USING users u
 WHERE g.id=$1 AND u.id=$2 AND u.enabled AND u.removed_at IS NULL AND (g.user_id=u.id OR u.role='admin')
 RETURNING g.user_id`, id, actor.ID).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.ErrDenied
	}
	if err != nil {
		return err
	}
	detail := auth.UserAudit(actor.ID, "succeeded", "")
	detail.SessionID = id
	detail.ResourceType = "user"
	if err = s.auth.AuditEventInTx(ctx, tx, actor.Username, "ssh_gateway.disconnect", fmt.Sprint(user), detail); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if r := s.runtime; r != nil {
		if v, ok := r.live.Load(id); ok {
			v.(*peer).close("disconnected")
		}
	}
	return nil
}

func (p *peer) admit(ctx context.Context) error {
	tx, err := p.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The user lock serializes quota checks across Panel processes, including
	// simultaneous public key logins and password resets.
	var one int
	err = tx.QueryRowContext(ctx, `SELECT coalesce(octet_length(u.totp_secret),0)>0, coalesce(l.locale,'')
 FROM users u JOIN ssh_gateway_server s ON s.singleton
 LEFT JOIN user_locale_preferences l ON l.user_id=u.id
 WHERE u.id=$1 AND u.enabled AND u.ssh_access_enabled AND u.username=$2 AND u.security_version=$3 AND u.removed_at IS NULL
 AND s.enabled AND s.version=$4 FOR UPDATE OF u`, p.ID, p.Username, p.Version, p.cfg.Version).Scan(&p.HasTOTP, &p.User.Locale)
	if err != nil {
		return err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM ssh_gateway_sessions WHERE user_id=$1 AND lease_until>clock_timestamp()`, p.ID).Scan(&count); err != nil {
		return err
	}
	if count >= p.cfg.MaxConnectionsPerUser {
		return authz.ErrDenied
	}
	if p.certificate.id != 0 {
		// Serialize admission with revocation. If admission wins, the
		// revoker must see its new lease before deleting sessions. If it
		// loses, a fresh snapshot below must see the new certificate state.
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM ssh_gateway_certificates
 WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL FOR SHARE`, p.certificate.id, p.ID).Scan(&one)
		if err != nil {
			return err
		}
	}
	if p.keyID != 0 {
		err = tx.QueryRowContext(ctx, `UPDATE ssh_gateway_keys SET last_used_at=clock_timestamp()
 WHERE id=$1 AND user_id=$2 AND fingerprint=$3 RETURNING 1`, p.keyID, p.ID, p.fingerprint).Scan(&one)
		if err != nil {
			return err
		}
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO ssh_gateway_sessions(id,user_id,source_ip,method,fingerprint,certificate_id)
 SELECT $1,$2,$3,$4,$5,nullif($6::bigint,0) WHERE $6=0 OR EXISTS (
 SELECT 1 FROM ssh_gateway_certificate_status WHERE id=$6 AND user_id=$2 AND status='active') RETURNING 1`,
		p.id, p.ID, p.ip, p.method, p.fingerprint, p.certificate.id).Scan(&one)
	if err != nil {
		return err
	}
	if err = p.s.auth.AuditEventInTx(ctx, tx, p.Username, "ssh_gateway.login", p.id, p.detail(nil, "succeeded", "")); err != nil {
		return err
	}
	return tx.Commit()
}

// checkIdentity is also used by backend leases. Every read ties this SSH
// session to its exact login key, account security revision and server epoch.
func (p *peer) checkIdentity(ctx context.Context) error {
	var ok bool
	err := p.s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ssh_gateway_sessions g
 JOIN users u ON u.id=g.user_id JOIN ssh_gateway_server s ON s.singleton
 WHERE g.id=$1 AND g.user_id=$2 AND g.lease_until>clock_timestamp()
 AND u.enabled AND u.ssh_access_enabled AND u.removed_at IS NULL AND u.security_version=$3 AND u.username=$4
 AND s.enabled AND s.version=$5
 AND ($6::bigint=0 OR EXISTS(SELECT 1 FROM ssh_gateway_keys WHERE user_id=g.user_id AND id=$6))
 AND ($7::bigint=0 OR (g.certificate_id=$7 AND EXISTS(
 SELECT 1 FROM ssh_gateway_certificate_status WHERE id=$7 AND user_id=g.user_id AND status='active'))))`,
		p.id, p.ID, p.Version, p.Username, p.cfg.Version, p.keyID, p.certificate.id).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return authz.ErrDenied
	}
	return nil
}

func (p *peer) check(ctx context.Context) error {
	if err := p.checkIdentity(ctx); err != nil {
		return err
	}
	if t := p.target.Load(); t != nil {
		if p.s.availability(*t) == "offline" {
			return authz.ErrDenied
		}
		return p.s.CheckTarget(ctx, &p.User, *t)
	}
	return nil
}

// RecheckAccount wakes local peers after a committed access change. Check
// the actual lease so a rapid re-enable cannot close a newer connection.
func (s *Service) RecheckAccount(user idgen.ID) {
	if s.runtime == nil {
		return
	}
	s.runtime.live.Range(func(_, v any) bool {
		p := v.(*peer)
		if p.ID == user {
			p.requestCheck()
		}
		return true
	})
}

func (p *peer) requestCheck() {
	select {
	case p.recheck <- struct{}{}:
	default:
	}
}

func (p *peer) watch() {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-p.recheck:
		case <-t.C:
		}
		if time.Since(time.Unix(0, p.last.Load())) >= time.Duration(p.cfg.IdleMinutes)*time.Minute {
			p.close("idle")
			return
		}
		ctx, cancel := context.WithTimeout(p.ctx, 3*time.Second)
		err := p.check(ctx)
		if err == nil {
			var one int
			err = p.s.db.QueryRowContext(ctx, `UPDATE ssh_gateway_sessions SET lease_until=clock_timestamp()+interval '20 seconds'
 WHERE id=$1 AND lease_until>clock_timestamp() RETURNING 1`, p.id).Scan(&one)
		}
		cancel()
		if err != nil {
			p.close("revoked")
			return
		}
	}
}
