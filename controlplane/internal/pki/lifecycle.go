package pki

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/workspace"
)

var (
	ErrLifecycleDenied   = errors.New("无权管理证书")
	ErrLifecycleConflict = errors.New("请刷新查看 CA 轮换阶段和节点信任状态")
	ErrRenewalIdentity   = errors.New("客户端证书身份无效或已失效")
)

// The database row serializes phase changes across control-plane instances.
// No timer retires an offline Agent or removes a trusted CA.
type AuthorityManager struct {
	db    *sql.DB
	audit *auth.Service
}

func NewAuthorityManager(db *sql.DB, audit *auth.Service) *AuthorityManager {
	return &AuthorityManager{db: db, audit: audit}
}

func (m *AuthorityManager) EnrollmentMaterial(ctx context.Context) (*CA, string, error) {
	snapshot, err := m.readAuthorities(ctx)
	if err != nil {
		return nil, "", err
	}
	return snapshot.authorities[snapshot.activeID.Int64], snapshot.trustBundle(true), nil
}

// Lock the lifecycle before the node row, as in renewal. A concurrent
// cutover must include a newly enrolled Connector in its readiness check.
func (m *AuthorityManager) WorkspaceEnrollmentMaterial(ctx context.Context, tx *sql.Tx) (*CA, string, error) {
	snapshot, err := loadAuthorities(ctx, tx, " FOR SHARE")
	if err != nil {
		return nil, "", err
	}
	return snapshot.authorities[snapshot.activeID.Int64], snapshot.trustBundle(true), nil
}

// EnrollmentPublicBundle returns the distributed CA certificates in a stable
// PEM encoding. No original PEM text or private key is included in the output.
func (m *AuthorityManager) EnrollmentPublicBundle(ctx context.Context) ([]byte, error) {
	snapshot, err := m.readAuthorities(ctx)
	if err != nil {
		return nil, err
	}
	var bundle []byte
	for _, authority := range snapshot.trustAuthorities(true) {
		bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.Cert.Raw})...)
	}
	return bundle, nil
}

type authoritySnapshot struct {
	revision                     idgen.Long
	phase                        string
	activeID, nextID, previousID sql.NullInt64
	authorities                  map[int64]*CA
}

// A handshake or stream validation may run while another Panel retires a
// CA. Read the lifecycle and all referenced material in the same snapshot.
// Mutations keep taking explicit lifecycle locks in their own transactions.
func (m *AuthorityManager) readAuthorities(ctx context.Context) (authoritySnapshot, error) {
	tx, err := m.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return authoritySnapshot{}, err
	}
	defer tx.Rollback()
	snapshot, err := loadAuthorities(ctx, tx, "")
	if err != nil {
		return authoritySnapshot{}, err
	}
	return snapshot, tx.Commit()
}

func loadAuthorities(ctx context.Context, reader *sql.Tx, lock string) (authoritySnapshot, error) {
	snapshot := authoritySnapshot{authorities: map[int64]*CA{}}
	err := reader.QueryRowContext(ctx, `SELECT revision,phase,active_ca_id,next_ca_id,previous_ca_id
FROM certificate_authority_lifecycle WHERE singleton`+lock).Scan(&snapshot.revision, &snapshot.phase, &snapshot.activeID, &snapshot.nextID, &snapshot.previousID)
	if err != nil {
		return snapshot, err
	}
	if !snapshot.activeID.Valid {
		return snapshot, errors.New("控制端 CA 尚未初始化")
	}
	for _, id := range []sql.NullInt64{snapshot.activeID, snapshot.nextID, snapshot.previousID} {
		if !id.Valid {
			continue
		}
		var cert, key string
		if err := reader.QueryRowContext(ctx, "SELECT cert_pem,key_pem FROM certificate_authorities WHERE id=$1 AND revoked_at IS NULL", id.Int64).Scan(&cert, &key); err != nil {
			return snapshot, err
		}
		ca, err := parseCA(cert, key)
		if err != nil {
			return snapshot, err
		}
		snapshot.authorities[id.Int64] = ca
	}
	return snapshot, nil
}

func (s authoritySnapshot) trustBundle(distribution bool) string {
	authorities := s.trustAuthorities(distribution)
	bundle := authorities[0].CACertPEM()
	for _, authority := range authorities[1:] {
		bundle += "\n" + authority.CACertPEM()
	}
	return bundle
}

func (s authoritySnapshot) trustAuthorities(distribution bool) []*CA {
	authorities := []*CA{s.authorities[s.activeID.Int64]}
	if s.nextID.Valid {
		authorities = append(authorities, s.authorities[s.nextID.Int64])
	}
	if s.previousID.Valid && (!distribution || s.phase != "retiring") {
		authorities = append(authorities, s.authorities[s.previousID.Int64])
	}
	return authorities
}

// Distribution keeps the exact transition bundle until retirement. An
// expired previous CA must no longer authenticate a peer in the meantime.
func (s authoritySnapshot) clientRoots(now time.Time) *x509.CertPool {
	pool := x509.NewCertPool()
	for _, ca := range s.trustAuthorities(false) {
		if !now.Before(ca.Cert.NotBefore) && now.Before(ca.Cert.NotAfter) {
			pool.AddCert(ca.Cert)
		}
	}
	return pool
}

// Read fresh trust state at each handshake, including across multiple panels.
// This avoids accepting new roots from an untrusted endpoint or stale process
// configuration after a phase change. Existing connections are not closed.
func (m *AuthorityManager) ServerTLSConfig(ctx context.Context, sans []string) (*tls.Config, error) {
	snapshot, err := m.readAuthorities(ctx)
	if err != nil {
		return nil, err
	}
	certificate, err := snapshot.authorities[snapshot.activeID.Int64].IssueServerCert(sans)
	if err != nil {
		return nil, err
	}
	pool := snapshot.clientRoots(time.Now())
	return &tls.Config{
		Certificates: []tls.Certificate{certificate}, ClientAuth: tls.VerifyClientCertIfGiven,
		ClientCAs: pool, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2"},
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return nil // First enrollment has no runtime identity yet.
			}
			checkCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var active bool
			leaf := state.PeerCertificates[0]
			if strings.HasPrefix(leaf.Subject.CommonName, workspace.IdentityPrefix) {
				if err := m.db.QueryRowContext(checkCtx, "SELECT EXISTS(SELECT 1 FROM ai_workspace_node WHERE identity=$1 AND key_hash=$2)", leaf.Subject.CommonName, secrets.Hash(string(leaf.RawSubjectPublicKeyInfo))).Scan(&active); err != nil || !active {
					return ErrRenewalIdentity
				}
				return nil
			}
			if err := m.db.QueryRowContext(checkCtx, `SELECT EXISTS(SELECT 1 FROM agents WHERE id=$1 AND revoked_at IS NULL)`,
				state.PeerCertificates[0].Subject.CommonName).Scan(&active); err != nil || !active {
				return ErrRenewalIdentity
			}
			return nil
		},
	}, nil
}

func fingerprint(certificate *x509.Certificate) string {
	hash := sha256.Sum256(certificate.Raw)
	return hex.EncodeToString(hash[:])
}

func parsePublicCertificate(value string) (*x509.Certificate, error) {
	block, _ := pem.Decode([]byte(value))
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("证书内容无效")
	}
	return x509.ParseCertificate(block.Bytes)
}

// ValidateClient rechecks current time and trust for new streams on an already
// established TLS connection. The original handshake is not perpetual authority.
func (m *AuthorityManager) ValidateClient(ctx context.Context, leaf *x509.Certificate, now time.Time) error {
	if leaf == nil {
		return ErrRenewalIdentity
	}
	snapshot, err := m.readAuthorities(ctx)
	if err != nil {
		return err
	}
	roots := snapshot.clientRoots(now)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return ErrRenewalIdentity
	}
	return nil
}

type Renewal struct {
	Certificate string
	TrustBundle string
	Revision    idgen.Long
}

// Recheck validity, trust and issuer using the same locked CA snapshot
// which will sign the reply. A long-lived transport may outlive its leaf.
func (s authoritySnapshot) renewalIssuer(leaf *x509.Certificate, acknowledged idgen.Long, now time.Time) (int64, error) {
	if leaf == nil || acknowledged < 0 || !now.Before(leaf.NotAfter) {
		return 0, ErrRenewalIdentity
	}
	chains, err := leaf.Verify(x509.VerifyOptions{Roots: s.clientRoots(now), CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	if err != nil {
		return 0, ErrRenewalIdentity
	}
	if acknowledged > s.revision {
		return 0, ErrLifecycleConflict
	}
	for id, ca := range s.authorities {
		if len(chains[0]) == 2 && chains[0][1].Equal(ca.Cert) {
			return id, nil
		}
	}
	return 0, ErrRenewalIdentity
}

// A leaf capped by the active root's expiry cannot be extended yet.
// Continue distributing the next CA and recording acknowledgements so that
// an administrator can still rotate the expiring authority.
func (s authoritySnapshot) needsRenewal(leaf *x509.Certificate, issuer int64, now time.Time) bool {
	return issuer != s.activeID.Int64 || (leaf.NotAfter.Sub(now) <= 30*24*time.Hour &&
		s.authorities[issuer].Cert.NotAfter.After(leaf.NotAfter))
}

func (s authoritySnapshot) renewLeaf(leaf *x509.Certificate, issuer int64, now time.Time) (string, *x509.Certificate, error) {
	encoded, err := s.authorities[s.activeID.Int64].IssueClientCertForKey(leaf.Subject.CommonName, leaf.PublicKey, now)
	if err != nil {
		return "", nil, err
	}
	certificate, err := parsePublicCertificate(encoded)
	if err != nil {
		return "", nil, err
	}
	if issuer == s.activeID.Int64 && !certificate.NotAfter.After(leaf.NotAfter) {
		return "", nil, errors.New("CA 剩余有效期不足，需要管理员维护")
	}
	return encoded, certificate, nil
}

// Renewal always revalidates time and database identity, even if the TLS
// connection was authenticated before expiry or revocation. Only public
// certificates are stored for idempotent replies; private keys stay on Agent.
func (m *AuthorityManager) Renew(ctx context.Context, leaf *x509.Certificate, acknowledged idgen.Long, now time.Time) (_ Renewal, operationErr error) {
	if leaf == nil || acknowledged < 0 || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return Renewal{}, ErrRenewalIdentity
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return Renewal{}, err
	}
	var issuanceAttempted bool
	var host idgen.ID
	var name string
	defer func() {
		_ = tx.Rollback()
		if operationErr == nil || !issuanceAttempted {
			return
		}
		detail := auth.AuditDetail{ActorType: "agent", Outcome: "failed", ReasonCode: "certificate_issue_failed", AgentID: leaf.Subject.CommonName, HostID: host, ResourceType: "agent", ResourceName: name, AgentName: name, HostName: name, CertificateKind: "client", PreviousPublicFingerprint: fingerprint(leaf)}
		if errors.Is(operationErr, auth.ErrAuditUnavailable) {
			detail.Outcome = "unknown"
			detail.ReasonCode = "audit_unavailable"
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := m.audit.AuditEvent(auditCtx, "Agent", "pki.client_certificate.renewal_failed", leaf.Subject.CommonName, detail); err != nil {
			operationErr = errors.Join(operationErr, err)
		}
	}()
	snapshot, err := loadAuthorities(ctx, tx, " FOR SHARE")
	if err != nil {
		return Renewal{}, err
	}
	issuer, err := snapshot.renewalIssuer(leaf, acknowledged, now)
	if err != nil {
		return Renewal{}, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT a.host_id,h.name FROM agents a JOIN hosts h ON h.id=a.host_id
WHERE a.id=$1 AND a.revoked_at IS NULL FOR UPDATE OF a`, leaf.Subject.CommonName).Scan(&host, &name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Renewal{}, ErrRenewalIdentity
		}
		return Renewal{}, err
	}
	ack := idgen.Long(0)
	if acknowledged == snapshot.revision {
		ack = acknowledged
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_certificate_status(agent_id,trust_revision,certificate_ca_id,certificate_fingerprint)
VALUES($1,$2,$3,$4) ON CONFLICT(agent_id) DO UPDATE SET
trust_revision=GREATEST(agent_certificate_status.trust_revision,EXCLUDED.trust_revision),certificate_ca_id=EXCLUDED.certificate_ca_id,
certificate_fingerprint=EXCLUDED.certificate_fingerprint,updated_at=now()`, leaf.Subject.CommonName, ack, issuer, fingerprint(leaf)); err != nil {
		return Renewal{}, err
	}
	result := Renewal{TrustBundle: snapshot.trustBundle(true), Revision: snapshot.revision}
	if snapshot.needsRenewal(leaf, issuer, now) {
		issuanceAttempted = true
		err := tx.QueryRowContext(ctx, `SELECT certificate_pem FROM agent_certificate_renewals
WHERE agent_id=$1 AND previous_fingerprint=$2 AND signing_ca_id=$3`, leaf.Subject.CommonName, fingerprint(leaf), snapshot.activeID.Int64).Scan(&result.Certificate)
		if errors.Is(err, sql.ErrNoRows) {
			var certificate *x509.Certificate
			result.Certificate, certificate, err = snapshot.renewLeaf(leaf, issuer, now)
			if err != nil {
				return Renewal{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_certificate_renewals(agent_id,previous_fingerprint,signing_ca_id,certificate_pem)
VALUES($1,$2,$3,$4)`, leaf.Subject.CommonName, fingerprint(leaf), snapshot.activeID.Int64, result.Certificate); err != nil {
				return Renewal{}, err
			}
			detail := auth.AuditDetail{ActorType: "agent", Outcome: "succeeded", AgentID: leaf.Subject.CommonName, HostID: host,
				ResourceType: "agent", ResourceName: name, HostName: name, AgentName: name, CertificateKind: "client",
				PublicFingerprint: fingerprint(certificate), PreviousPublicFingerprint: fingerprint(leaf), CertificateSerial: certificate.SerialNumber.Text(16), CertificateNotAfter: &certificate.NotAfter}
			if err := m.audit.AuditEventInTx(ctx, tx, "Agent", "pki.client_certificate.renewed", leaf.Subject.CommonName, detail); err != nil {
				return Renewal{}, err
			}
		} else if err != nil {
			return Renewal{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Renewal{}, err
	}
	return result, nil
}
