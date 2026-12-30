package pki

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/workspace"
)

// A registered Connector participates even while offline. An installation
// without a Connector has no additional rotation requirements.
type WorkspaceCertificateProgress struct {
	Identity           string     `json:"identity"`
	Online             bool       `json:"online"`
	CanSkip            bool       `json:"can_skip"`
	Trusted            bool       `json:"trusted"`
	CertificateUpdated bool       `json:"certificate_updated"`
	NotAfter           *time.Time `json:"not_after,omitempty"`
}

// WorkspaceSkip is scoped to one administrator-confirmed transition. Connected
// checks the live channel, including a draining or not-yet-ready Connector.
type WorkspaceSkip struct {
	Identity  string
	Connected func() bool
}

func workspaceProgress(ctx context.Context, tx *sql.Tx, snapshot authoritySnapshot, agents []AgentCertificateProgress) (*WorkspaceCertificateProgress, error) {
	var out WorkspaceCertificateProgress
	// The handshake writes last_seen_at before admitting a channel. Keep the
	// row locked through commit so a reconnect cannot race an offline skip.
	// Recent activity also covers a Connector attached to another Panel.
	err := tx.QueryRowContext(ctx, `SELECT identity,COALESCE(last_seen_at >= now()-interval '45 seconds',false),
 trust_revision=$1,COALESCE(certificate_ca_id=$2,false),certificate_not_after
 FROM ai_workspace_node WHERE singleton AND identity IS NOT NULL FOR SHARE`, snapshot.revision, snapshot.activeID.Int64).
		Scan(&out.Identity, &out.Online, &out.Trusted, &out.CertificateUpdated, &out.NotAfter)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if out.NotAfter == nil || !time.Now().Before(*out.NotAfter) {
		out.Trusted, out.CertificateUpdated = false, false
	}
	if !out.Online && snapshot.phase != "stable" {
		needsNew := snapshot.phase == "transition" || snapshot.phase == "retiring"
		out.CanSkip = !out.Trusted || needsNew && !out.CertificateUpdated
		for _, agent := range agents {
			if !agent.Trusted || needsNew && !agent.CertificateUpdated {
				out.CanSkip = false
				break
			}
		}
	}
	return &out, nil
}

// RenewWorkspace accepts only the enrolled Connector key. A reply lost on
// the wire can be replayed without issuing or auditing a second certificate.
// Progress records the TLS peer, never a certificate we merely sent out.
func (m *AuthorityManager) RenewWorkspace(ctx context.Context, leaf *x509.Certificate, acknowledged idgen.Long, now time.Time) (Renewal, error) {
	if leaf == nil || !strings.HasPrefix(leaf.Subject.CommonName, workspace.IdentityPrefix) {
		return Renewal{}, ErrRenewalIdentity
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return Renewal{}, err
	}
	defer tx.Rollback()
	snapshot, err := loadAuthorities(ctx, tx, " FOR SHARE")
	if err != nil {
		return Renewal{}, err
	}
	issuer, err := snapshot.renewalIssuer(leaf, acknowledged, now)
	if err != nil {
		return Renewal{}, err
	}
	var cached string
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN renewal_previous=$3 AND renewal_ca_id=$4 THEN renewal_pem ELSE '' END
 FROM ai_workspace_node WHERE singleton AND identity=$1 AND key_hash=$2 FOR UPDATE`,
		leaf.Subject.CommonName, secrets.Hash(string(leaf.RawSubjectPublicKeyInfo)), fingerprint(leaf), snapshot.activeID.Int64).Scan(&cached)
	if errors.Is(err, sql.ErrNoRows) {
		return Renewal{}, ErrRenewalIdentity
	}
	if err != nil {
		return Renewal{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ai_workspace_node SET trust_revision=$1,certificate_ca_id=$2,certificate_not_after=$3
 WHERE singleton AND (trust_revision,certificate_ca_id,certificate_not_after) IS DISTINCT FROM ($1,$2,$3)`,
		acknowledged, issuer, leaf.NotAfter); err != nil {
		return Renewal{}, err
	}
	result := Renewal{TrustBundle: snapshot.trustBundle(true), Revision: snapshot.revision}
	if snapshot.needsRenewal(leaf, issuer, now) {
		result.Certificate = cached
		if cached == "" {
			result.Certificate, err = m.issueWorkspace(ctx, tx, snapshot, leaf, issuer, now)
			if err != nil {
				return Renewal{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return Renewal{}, err
	}
	return result, nil
}

func (m *AuthorityManager) issueWorkspace(ctx context.Context, tx *sql.Tx, snapshot authoritySnapshot, leaf *x509.Certificate, issuer int64, now time.Time) (string, error) {
	encoded, cert, err := snapshot.renewLeaf(leaf, issuer, now)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ai_workspace_node SET renewal_previous=$1,renewal_ca_id=$2,renewal_pem=$3 WHERE singleton`,
		fingerprint(leaf), snapshot.activeID.Int64, encoded); err != nil {
		return "", err
	}
	detail := auth.AuditDetail{ActorType: "system", Outcome: "succeeded", CertificateKind: "client",
		PublicFingerprint: fingerprint(cert), PreviousPublicFingerprint: fingerprint(leaf),
		CertificateSerial: cert.SerialNumber.Text(16), CertificateNotAfter: &cert.NotAfter}
	if err := m.audit.AuditEventInTx(ctx, tx, leaf.Subject.CommonName, "ai.workspace.certificate", "ai_workspace", detail); err != nil {
		return "", err
	}
	return encoded, nil
}
