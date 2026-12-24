package sshgate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"golang.org/x/crypto/ssh"
)

const CertificateScope = oauth.SSHCertificateScope

type CertificateRequest struct {
	HostID       idgen.ID `json:"host_id"`
	Transport    string   `json:"transport"`
	ConnectionID idgen.ID `json:"connection_id,omitempty"`
	PublicKey    string   `json:"public_key"`
	TTLSeconds   int      `json:"ttl_seconds,omitempty"`
}

type IssuedCertificate struct {
	Endpoint
	Target
	CertificateID  idgen.ID  `json:"certificate_id"`
	Certificate    string    `json:"certificate"`
	KeyFingerprint string    `json:"key_fingerprint"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// Only a validated MCP grant can mint a certificate. The caller supplies a
// fresh public key, never an account identity, principal or private key.
func (s *Service) IssueCertificate(ctx context.Context, grant oauth.Grant, req CertificateRequest) (IssuedCertificate, error) {
	var out IssuedCertificate
	if !grant.HasScope(CertificateScope) || !grant.AllowsHost(req.HostID) {
		return out, authz.ErrDenied
	}
	if !((req.Transport == "agent" && req.ConnectionID == 0) || (req.Transport == "ssh" && req.ConnectionID > 0)) {
		return out, ErrInvalid
	}
	pub, err := parseKey(req.PublicKey)
	if err != nil || pub.Type() != ssh.KeyAlgoED25519 {
		return out, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	g, err := oauth.LockIssuedGrant(ctx, tx, grant)
	if err != nil {
		if errors.Is(err, oauth.ErrInvalidGrant) {
			return out, authz.ErrDenied
		}
		return out, err
	}
	if !g.HasScope(CertificateScope) || !g.AllowsHost(req.HostID) {
		return out, authz.ErrDenied
	}
	ca, err := readCA(ctx, tx, true)
	if err != nil {
		return out, err
	}
	v, err := readServer(ctx, tx, true)
	if err != nil {
		return out, err
	}
	endpoint := s.endpoint(v)
	if !ca.Enabled || !v.PublicKeyAuth || !endpoint.Enabled {
		return out, credential.ErrUnavailable
	}
	ttl := req.TTLSeconds
	if ttl == 0 {
		ttl = 60 * ca.DefaultMinutes
	}
	if ttl < 60 || ttl > 60*ca.MaxMinutes {
		return out, ErrInvalid
	}
	targets, err := s.targets(ctx, tx, g.Actor, req.HostID)
	if err != nil {
		return out, err
	}
	var target Target
	for _, t := range targets {
		if t.Transport == req.Transport && t.ConnectionID == req.ConnectionID {
			target = t
			break
		}
	}
	if target.Binding == "" {
		return out, authz.ErrDenied
	}
	if target.Availability == "offline" {
		return out, credential.ErrUnavailable
	}
	signer, err := s.caSigner(ca)
	if err != nil {
		return out, err
	}
	id := s.ids.NewID()
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(time.Duration(ttl) * time.Second)
	if g.ExpiresAt.Before(end) {
		end = g.ExpiresAt.UTC().Truncate(time.Second)
	}
	if !end.After(now) {
		return out, authz.ErrDenied
	}
	cert := &ssh.Certificate{
		Key: pub, CertType: ssh.UserCert, Serial: uint64(id), KeyId: fmt.Sprintf("opscairn-%d", id),
		ValidPrincipals: []string{target.Login}, ValidAfter: uint64(now.Unix()), ValidBefore: uint64(end.Unix()),
		Permissions: ssh.Permissions{Extensions: map[string]string{"permit-pty": "", "permit-port-forwarding": ""}},
	}
	if err = cert.SignCert(rand.Reader, signer); err != nil {
		return out, err
	}
	digest := sha256.Sum256(cert.Marshal())
	fp := ssh.FingerprintSHA256(pub)
	// Both key registration and issuance hold the same user row lock. A
	// one-time key must not also work as a reusable, unbound login key.
	var one int
	err = tx.QueryRowContext(ctx, `INSERT INTO ssh_gateway_certificates
 (id,user_id,grant_id,host_id,host_name,connection_number,ssh_connection_id,remote_user,binding,login,fingerprint,certificate_hash,issued_at,expires_at)
 SELECT $1,$2,$3,$4,$5,$6,nullif($7::bigint,0),$8,$9,$10,$11,$12,$13,$14
 WHERE NOT EXISTS(SELECT 1 FROM ssh_gateway_keys WHERE user_id=$2 AND fingerprint=$11)
 ON CONFLICT (user_id,fingerprint) DO NOTHING RETURNING 1`,
		id, g.Actor.ID, g.ID, target.HostID, target.HostName, target.Number, target.ConnectionID, target.RemoteUser,
		target.Binding, target.Login, fp, digest[:], now, end).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrConflict
	}
	if err != nil {
		return out, err
	}
	detail := auth.UserAudit(g.Actor.ID, "succeeded", fmt.Sprintf("grant=%d", g.ID))
	detail.ResourceType, detail.ResourceName = "credential", g.ClientName
	detail.CredentialID, detail.PublicFingerprint, detail.ExpiresAt = id, fp, &end
	detail.HostID, detail.HostName = target.HostID, target.HostName
	detail.ConnectionID, detail.ConnectionName = target.ConnectionID, target.ConnectionName
	detail.AuthenticationUsername, detail.ResourceContext = target.RemoteUser, target.Login
	if target.ConnectionID == 0 {
		detail.AgentID = target.Binding
	}
	if err = s.auth.AuditEventInTx(ctx, tx, g.Actor.Username, "ssh_gateway.certificate.issue", fmt.Sprint(id), detail); err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	return IssuedCertificate{Endpoint: endpoint, Target: target, CertificateID: id, KeyFingerprint: fp,
		Certificate: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert))), ExpiresAt: end}, nil
}

// CertificateAccess omits CA key material and internal bind addresses.
type CertificateAccess struct {
	Endpoint
	IssuanceEnabled bool `json:"issuance_enabled"`
	DefaultSeconds  int  `json:"default_seconds"`
	MaxSeconds      int  `json:"max_seconds"`
}

func (s *Service) CertificateAccess(ctx context.Context, actor *auth.User) (CertificateAccess, error) {
	v, err := s.accountSettings(ctx, actor)
	if err != nil || !v.Enabled {
		return CertificateAccess{}, err
	}
	var access CertificateAccess
	var enabled bool
	err = s.db.QueryRowContext(ctx, `SELECT enabled,default_minutes*60,max_minutes*60 FROM ssh_gateway_ca WHERE singleton`).Scan(&enabled, &access.DefaultSeconds, &access.MaxSeconds)
	if err != nil {
		return CertificateAccess{}, err
	}
	access.Endpoint = s.endpoint(v)
	access.IssuanceEnabled = access.Enabled && enabled && v.PublicKeyAuth
	return access, nil
}
