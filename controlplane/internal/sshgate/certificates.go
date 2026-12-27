package sshgate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

type Certificate struct {
	ID          idgen.ID  `json:"id"`
	Serial      idgen.ID  `json:"serial"`
	Login       string    `json:"login"`
	HostName    string    `json:"host_name"`
	Transport   string    `json:"transport"`
	RemoteUser  string    `json:"remote_user,omitempty"`
	ClientName  string    `json:"client_name"`
	Fingerprint string    `json:"fingerprint"`
	IssuedAt    time.Time `json:"issued_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	Status      string    `json:"status"`
}

type CertificateQuery struct {
	Cursor      idgen.ID `json:"cursor,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
}

type CertificatePage struct {
	Items      []Certificate `json:"items"`
	NextCursor *idgen.ID     `json:"next_cursor"`
}

// Only the personal settings page may manage certificates across grants.
func (s *Service) Certificates(ctx context.Context, actor *auth.User, cursor idgen.ID) (CertificatePage, error) {
	return s.certificates(ctx, actor, 0, CertificateQuery{Cursor: cursor})
}

func (s *Service) GrantCertificates(ctx context.Context, g oauth.Grant, query CertificateQuery) (CertificatePage, error) {
	if g.ID <= 0 || !g.HasScope(CertificateScope) {
		return CertificatePage{}, authz.ErrDenied
	}
	return s.certificates(ctx, g.Actor, g.ID, query)
}

// Personal settings ($2 = 0) retain certificate history. MCP clients can
// only manage certificates for hosts still covered by their own grant.
const certificateScopeFilter = `($2::bigint=0 OR (cert.grant_id=$2 AND EXISTS (
 SELECT 1 FROM mcp_grants g WHERE g.id=cert.grant_id AND g.revoked_at IS NULL
 AND g.expires_at>clock_timestamp() AND 'ssh.certificates'=ANY(string_to_array(g.scopes,' '))
 AND (g.all_resources OR g.host_ids ? cert.host_id::text))))`

func (s *Service) certificates(ctx context.Context, actor *auth.User, grant idgen.ID, query CertificateQuery) (CertificatePage, error) {
	if actor == nil || actor.ID <= 0 {
		return CertificatePage{}, authz.ErrDenied
	}
	if query.Cursor < 0 || len(query.Fingerprint) > 64 {
		return CertificatePage{}, ErrInvalid
	}
	const size = 25
	// The last visible serial is the cursor. Resolve it within the same
	// owner, grant and filter. Multiple certificates can share a second.
	rows, err := s.db.QueryContext(ctx, `SELECT id,login,host_name,ssh_connection_id IS NULL,remote_user,client_name,
 fingerprint,issued_at,expires_at,status FROM ssh_gateway_certificate_status cert
 WHERE user_id=$1 AND `+certificateScopeFilter+` AND ($5::text='' OR fingerprint=$5)
 AND ($4::bigint=0 OR (issued_at,id) < (
    SELECT issued_at,id FROM ssh_gateway_certificates cert WHERE id=$4 AND user_id=$1
    AND `+certificateScopeFilter+` AND ($5='' OR fingerprint=$5)))
 ORDER BY issued_at DESC,id DESC LIMIT $3`, actor.ID, grant, size+1, query.Cursor, query.Fingerprint)
	if err != nil {
		return CertificatePage{}, err
	}
	defer rows.Close()
	out := []Certificate{}
	for rows.Next() {
		var c Certificate
		var agent bool
		if err := rows.Scan(&c.ID, &c.Login, &c.HostName, &agent, &c.RemoteUser, &c.ClientName, &c.Fingerprint, &c.IssuedAt, &c.ExpiresAt, &c.Status); err != nil {
			return CertificatePage{}, err
		}
		c.Serial, c.Transport = c.ID, "ssh"
		if agent {
			c.Transport = "agent"
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return CertificatePage{}, err
	}
	page := CertificatePage{Items: out}
	if len(out) > size {
		page.Items, page.NextCursor = out[:size], &out[size-1].ID
	}
	return page, nil
}

func (s *Service) RevokeCertificate(ctx context.Context, actor *auth.User, id idgen.ID) error {
	return s.revokeCertificate(ctx, actor, 0, id)
}

func (s *Service) RevokeGrantCertificate(ctx context.Context, g oauth.Grant, id idgen.ID) error {
	if g.ID <= 0 || !g.HasScope(CertificateScope) {
		return authz.ErrDenied
	}
	return s.revokeCertificate(ctx, g.Actor, g.ID, id)
}

func (s *Service) revokeCertificate(ctx context.Context, actor *auth.User, grant, id idgen.ID) error {
	if actor == nil || actor.ID <= 0 || id <= 0 {
		return authz.ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var source idgen.ID
	var fp, login string
	var revoked bool
	err = tx.QueryRowContext(ctx, `SELECT grant_id,fingerprint,login,revoked_at IS NOT NULL FROM ssh_gateway_certificates cert
 WHERE id=$3 AND user_id=$1 AND `+certificateScopeFilter+` FOR UPDATE`, actor.ID, grant, id).
		Scan(&source, &fp, &login, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.ErrDenied
	}
	if err != nil || revoked {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ssh_gateway_certificates SET revoked_at=clock_timestamp() WHERE id=$1", id); err != nil {
		return err
	}
	closed, err := deleteCertificateSessions(ctx, tx, id)
	if err != nil {
		return err
	}
	detail := auth.UserAudit(actor.ID, "succeeded", fmt.Sprintf("grant=%d", source))
	detail.ResourceType, detail.CredentialID, detail.ResourceContext, detail.PublicFingerprint = "credential", id, login, fp
	if err = s.auth.AuditEventInTx(ctx, tx, actor.Username, "ssh_gateway.certificate.revoke", fmt.Sprint(id), detail); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.closeCertificateSessions(closed)
	return nil
}

// Delete leases atomically with revocation. Other Panels observe missing
// leases on their next check. Local connections can close immediately.
func deleteCertificateSessions(ctx context.Context, tx *sql.Tx, id idgen.ID) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `DELETE FROM ssh_gateway_sessions WHERE certificate_id IS NOT NULL
 AND ($1::bigint=0 OR certificate_id=$1) RETURNING id::text`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			return nil, err
		}
		ids = append(ids, session)
	}
	return ids, rows.Err()
}

func (s *Service) closeCertificateSessions(ids []string) {
	if s.runtime == nil {
		return
	}
	for _, id := range ids {
		if v, ok := s.runtime.live.Load(id); ok {
			v.(*peer).close("certificate_revoked")
		}
	}
}

// GrantRevoked runs after the OAuth transaction commits. Wake certificate
// sessions after a partial restriction or global change so connections
// that are still authorized stay open. Peers on other Panels retain periodic database revalidation.
func (s *Service) GrantRevoked(grant idgen.ID) {
	if s.runtime == nil {
		return
	}
	s.runtime.live.Range(func(_, value any) bool {
		p := value.(*peer)
		if p.certificate.id == 0 {
			return true
		}
		if grant == 0 {
			p.requestCheck()
		} else if p.certificate.grant == grant {
			p.close("grant_revoked")
		}
		return true
	})
}
