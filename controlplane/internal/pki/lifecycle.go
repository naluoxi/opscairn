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
	ErrLifecycleDenied   = errors.New("无权管理 Agent 证书")
	ErrLifecycleConflict = errors.New("请刷新查看证书阶段和 Agent 信任状态")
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
	snapshot, err := loadAuthorities(ctx, m.db, "")
	if err != nil {
		return nil, "", err
	}
	return snapshot.authorities[snapshot.activeID.Int64], snapshot.trustBundle(true), nil
}

// EnrollmentPublicBundle returns the distributed CA certificates in a stable
// PEM encoding. No original PEM text or private key is included in the output.
func (m *AuthorityManager) EnrollmentPublicBundle(ctx context.Context) ([]byte, error) {
	snapshot, err := loadAuthorities(ctx, m.db, "")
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

type authorityReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadAuthorities(ctx context.Context, reader authorityReader, lock string) (authoritySnapshot, error) {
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

// Read fresh trust state at each handshake, including across multiple panels.
// This avoids accepting new roots from an untrusted endpoint or stale process
// configuration after a phase change. Existing connections are not closed.
func (m *AuthorityManager) ServerTLSConfig(ctx context.Context, sans []string) (*tls.Config, error) {
	snapshot, err := loadAuthorities(ctx, m.db, "")
	if err != nil {
		return nil, err
	}
	certificate, err := snapshot.authorities[snapshot.activeID.Int64].IssueServerCert(sans)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(snapshot.trustBundle(false))) {
		return nil, errors.New("CA 信任集合无效")
	}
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
	snapshot, err := loadAuthorities(ctx, m.db, "")
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(snapshot.trustBundle(false)))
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
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(snapshot.trustBundle(false)))
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return Renewal{}, ErrRenewalIdentity
	}
	if err := tx.QueryRowContext(ctx, `SELECT a.host_id,h.name FROM agents a JOIN hosts h ON h.id=a.host_id
WHERE a.id=$1 AND a.revoked_at IS NULL FOR UPDATE OF a`, leaf.Subject.CommonName).Scan(&host, &name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Renewal{}, ErrRenewalIdentity
		}
		return Renewal{}, err
	}
	var issuer int64
	for id, ca := range snapshot.authorities {
		if leaf.CheckSignatureFrom(ca.Cert) == nil {
			issuer = id
			break
		}
	}
	if issuer == 0 {
		return Renewal{}, ErrRenewalIdentity
	}
	ack := idgen.Long(0)
	if acknowledged == snapshot.revision {
		ack = acknowledged
	} else if acknowledged > snapshot.revision {
		return Renewal{}, ErrLifecycleConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_certificate_status(agent_id,trust_revision,certificate_ca_id,certificate_fingerprint)
VALUES($1,$2,$3,$4) ON CONFLICT(agent_id) DO UPDATE SET
trust_revision=GREATEST(agent_certificate_status.trust_revision,EXCLUDED.trust_revision),certificate_ca_id=EXCLUDED.certificate_ca_id,
certificate_fingerprint=EXCLUDED.certificate_fingerprint,updated_at=now()`, leaf.Subject.CommonName, ack, issuer, fingerprint(leaf)); err != nil {
		return Renewal{}, err
	}
	result := Renewal{TrustBundle: snapshot.trustBundle(true), Revision: snapshot.revision}
	if issuer != snapshot.activeID.Int64 || leaf.NotAfter.Sub(now) <= 30*24*time.Hour {
		issuanceAttempted = true
		err := tx.QueryRowContext(ctx, `SELECT certificate_pem FROM agent_certificate_renewals
WHERE agent_id=$1 AND previous_fingerprint=$2 AND signing_ca_id=$3`, leaf.Subject.CommonName, fingerprint(leaf), snapshot.activeID.Int64).Scan(&result.Certificate)
		if errors.Is(err, sql.ErrNoRows) {
			result.Certificate, err = snapshot.authorities[snapshot.activeID.Int64].IssueClientCertForKey(leaf.Subject.CommonName, leaf.PublicKey, now)
			if err != nil {
				return Renewal{}, err
			}
			certificate, err := parsePublicCertificate(result.Certificate)
			if err != nil {
				return Renewal{}, err
			}
			if issuer == snapshot.activeID.Int64 && !certificate.NotAfter.After(leaf.NotAfter) {
				return Renewal{}, errors.New("CA 剩余有效期不足，需要管理员维护")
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
