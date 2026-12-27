package sshgate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

type certificateIdentity struct {
	id, grant, host, connection idgen.ID
	binding                     string
	expires                     time.Time
}

func (c certificateIdentity) matches(t Target) bool {
	return c.id == 0 || (t.HostID == c.host && t.ConnectionID == c.connection && t.Binding == c.binding)
}

func (s *Service) lookupCertificate(ctx context.Context, raw string, login Login, cert *ssh.Certificate) (identity, error) {
	if login.Connection == 0 || raw != login.String() || len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != raw ||
		cert.CertType != ssh.UserCert || cert.Serial == 0 || cert.Serial > math.MaxInt64 ||
		cert.Key.Type() != ssh.KeyAlgoED25519 || cert.SignatureKey.Type() != ssh.KeyAlgoED25519 || len(cert.CriticalOptions) != 0 {
		return identity{}, errLogin
	}
	a := identity{login: login, method: "certificate", fingerprint: ssh.FingerprintSHA256(cert.Key)}
	c := &a.certificate
	c.id = idgen.ID(cert.Serial)
	digest := sha256.Sum256(cert.Marshal())
	var authority []byte
	err := s.db.QueryRowContext(ctx, `SELECT u.id,u.username,u.role,u.enabled,u.security_version,
 v.grant_id,v.host_id,coalesce(v.ssh_connection_id,0),v.binding,v.expires_at,ca.public_key
 FROM ssh_gateway_certificate_status v JOIN users u ON u.id=v.user_id JOIN ssh_gateway_ca ca ON ca.singleton
 WHERE v.id=$1 AND v.login=$2 AND v.certificate_hash=$3 AND u.username=$4 AND u.ssh_access_enabled AND v.status='active'`,
		c.id, raw, digest[:], login.Username).Scan(&a.ID, &a.Username, &a.Role, &a.Enabled, &a.Version,
		&c.grant, &c.host, &c.connection, &c.binding, &c.expires, &authority)
	// CheckCert checks signature, validity, critical options and principal.
	// The CA trust decision is ours and must precede acceptance.
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return identity{}, err
	}
	if err != nil || !bytes.Equal(authority, cert.SignatureKey.Marshal()) || (&ssh.CertChecker{}).CheckCert(raw, cert) != nil {
		return identity{}, errLogin
	}
	target := Target{HostID: c.host, ConnectionID: c.connection, Number: login.Connection, Binding: c.binding}
	if s.CheckTarget(ctx, &a.User, target) != nil {
		return identity{}, errLogin
	}
	return a, nil
}
