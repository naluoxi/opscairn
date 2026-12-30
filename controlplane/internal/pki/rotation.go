package pki

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type AuthorityView struct {
	ID          idgen.ID  `json:"id"`
	Role        string    `json:"role"`
	RoleCode    string    `json:"role_code"`
	NotAfter    time.Time `json:"not_after"`
	Fingerprint string    `json:"fingerprint"`
	Serial      string    `json:"serial"`
}

type AgentCertificateProgress struct {
	AgentID            string `json:"agent_id"`
	HostName           string `json:"host_name"`
	Trusted            bool   `json:"trusted"`
	CertificateUpdated bool   `json:"certificate_updated"`
}

type AuthorityStatus struct {
	Revision      idgen.Long                    `json:"revision"`
	Phase         string                        `json:"phase"`
	Authorities   []AuthorityView               `json:"authorities"`
	Agents        []AgentCertificateProgress    `json:"agents"`
	Workspace     *WorkspaceCertificateProgress `json:"workspace,omitempty"`
	ExpiryWarning bool                          `json:"expiry_warning"`
}

func (m *AuthorityManager) adminTransaction(ctx context.Context, actor *auth.User) (*sql.Tx, string, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, "", ErrLifecycleDenied
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username); err != nil {
		tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrLifecycleDenied
		}
		return nil, "", err
	}
	return tx, username, nil
}

func authorityProgress(ctx context.Context, tx *sql.Tx, snapshot authoritySnapshot) ([]AgentCertificateProgress, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id,h.name,COALESCE(s.trust_revision,0)=$1,
COALESCE(s.certificate_ca_id,0)=$2 FROM agents a JOIN hosts h ON h.id=a.host_id
LEFT JOIN agent_certificate_status s ON s.agent_id=a.id WHERE a.revoked_at IS NULL ORDER BY h.name,a.id`, snapshot.revision, snapshot.activeID.Int64)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AgentCertificateProgress{}
	for rows.Next() {
		var item AgentCertificateProgress
		if err := rows.Scan(&item.AgentID, &item.HostName, &item.Trusted, &item.CertificateUpdated); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (m *AuthorityManager) Status(ctx context.Context, actor *auth.User) (AuthorityStatus, error) {
	tx, _, err := m.adminTransaction(ctx, actor)
	if err != nil {
		return AuthorityStatus{}, err
	}
	defer tx.Rollback()
	snapshot, err := loadAuthorities(ctx, tx, " FOR SHARE")
	if err != nil {
		return AuthorityStatus{}, err
	}
	status := AuthorityStatus{Revision: snapshot.revision, Phase: snapshot.phase, Authorities: []AuthorityView{}}
	for _, entry := range []struct {
		id   sql.NullInt64
		role string
		code string
	}{
		{snapshot.activeID, "在役 CA", "active"},
		{snapshot.nextID, "待启用 CA", "next"},
		{snapshot.previousID, "待退休 CA", "previous"},
	} {
		if !entry.id.Valid {
			continue
		}
		ca := snapshot.authorities[entry.id.Int64]
		status.Authorities = append(status.Authorities, AuthorityView{
			ID: idgen.ID(entry.id.Int64), Role: entry.role, RoleCode: entry.code,
			NotAfter: ca.Cert.NotAfter, Fingerprint: fingerprint(ca.Cert), Serial: ca.Cert.SerialNumber.Text(16),
		})
		if ca.Cert.NotAfter.Before(time.Now().Add(180 * 24 * time.Hour)) {
			status.ExpiryWarning = true
		}
	}
	status.Agents, err = authorityProgress(ctx, tx, snapshot)
	if err != nil {
		return AuthorityStatus{}, err
	}
	status.Workspace, err = workspaceProgress(ctx, tx, snapshot, status.Agents)
	if err != nil {
		return AuthorityStatus{}, err
	}
	return status, tx.Commit()
}

// Every transition is requested by an administrator and bound to the displayed
// revision. Retirement has a distribution stage: nodes remove the old root
// before the administrator can finally retire the old root on the panel.
func (m *AuthorityManager) Advance(ctx context.Context, actor *auth.User, action string, revision idgen.Long) error {
	return m.AdvanceWithWorkspace(ctx, actor, action, revision, nil)
}

func (m *AuthorityManager) AdvanceWithWorkspace(ctx context.Context, actor *auth.User, action string, revision idgen.Long, skip *WorkspaceSkip) (operationErr error) {
	var transaction *sql.Tx
	var commitAttempted bool
	defer func() {
		if transaction != nil {
			_ = transaction.Rollback()
		}
		if operationErr == nil {
			return
		}
		detail := auth.AuditDetail{ActorType: "unknown", Outcome: "failed", ReasonCode: "operation_failed", ResourceType: "certificate_authority", ResourceName: "控制端 CA"}
		if skip != nil {
			detail.WorkspaceSkipRequested = true
			if revision > 0 {
				detail.Revision = revision
			}
		}
		username := "unknown"
		if actor != nil {
			detail.ActorType = "user"
			detail.ActorID = actor.ID
			username = actor.Username
		}
		switch {
		case errors.Is(operationErr, ErrLifecycleDenied):
			detail.Outcome = "denied"
			detail.ReasonCode = "access_denied"
		case errors.Is(operationErr, ErrLifecycleConflict):
			detail.ReasonCode = "conflict"
		case errors.Is(operationErr, auth.ErrAuditUnavailable):
			detail.Outcome = "unknown"
			detail.ReasonCode = "audit_unavailable"
		}
		switch action {
		case "prepare", "cutover", "retire", "finalize":
			detail.ChangeKind = action
		default:
			detail.ChangeKind = "invalid_action"
		}
		if commitAttempted {
			detail.Outcome = "unknown"
			detail.ReasonCode = "storage_error"
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := m.audit.AuditEvent(auditCtx, username, "pki.ca.failed", "", detail); err != nil {
			operationErr = errors.Join(operationErr, err)
		}
	}()
	tx, username, err := m.adminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	transaction = tx
	snapshot, err := loadAuthorities(ctx, tx, " FOR UPDATE")
	if err != nil {
		return err
	}
	if revision != snapshot.revision {
		return ErrLifecycleConflict
	}
	items, err := authorityProgress(ctx, tx, snapshot)
	if err != nil {
		return err
	}
	allTrusted, allNew := true, true
	for _, item := range items {
		allTrusted = allTrusted && item.Trusted
		allNew = allNew && item.CertificateUpdated
	}
	node, err := workspaceProgress(ctx, tx, snapshot, items)
	if err != nil {
		return err
	}
	if skip != nil {
		if node == nil || !node.CanSkip || node.Identity != skip.Identity || skip.Connected == nil || skip.Connected() {
			return ErrLifecycleConflict
		}
	} else if node != nil {
		allTrusted = allTrusted && node.Trusted
		allNew = allNew && node.CertificateUpdated
	}
	var auditCA *CA
	var target int64
	switch action {
	case "prepare":
		if snapshot.phase != "stable" {
			return ErrLifecycleConflict
		}
		ca, err := generateCA()
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "INSERT INTO certificate_authorities(id,cert_pem,key_pem) SELECT COALESCE(MAX(id),0)+1,$1,$2 FROM certificate_authorities RETURNING id", ca.certPEM, ca.keyPEM).Scan(&target); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE certificate_authority_lifecycle SET phase='preparing',next_ca_id=$1,revision=revision+1 WHERE singleton", target); err != nil {
			return err
		}
		auditCA = ca
	case "cutover":
		if snapshot.phase != "preparing" || !allTrusted {
			return ErrLifecycleConflict
		}
		target = snapshot.nextID.Int64
		auditCA = snapshot.authorities[target]
		if !time.Now().Before(auditCA.Cert.NotAfter) {
			return ErrLifecycleConflict
		}
		if _, err := tx.ExecContext(ctx, "UPDATE certificate_authority_lifecycle SET phase='transition',previous_ca_id=active_ca_id,active_ca_id=next_ca_id,next_ca_id=NULL,revision=revision+1 WHERE singleton"); err != nil {
			return err
		}
	case "retire":
		if snapshot.phase != "transition" || !allTrusted || !allNew {
			return ErrLifecycleConflict
		}
		target = snapshot.previousID.Int64
		auditCA = snapshot.authorities[target]
		if _, err := tx.ExecContext(ctx, "UPDATE certificate_authority_lifecycle SET phase='retiring',revision=revision+1 WHERE singleton"); err != nil {
			return err
		}
	case "finalize":
		if snapshot.phase != "retiring" || !allTrusted || !allNew {
			return ErrLifecycleConflict
		}
		target = snapshot.previousID.Int64
		auditCA = snapshot.authorities[target]
		if _, err := tx.ExecContext(ctx, "UPDATE certificate_authority_lifecycle SET phase='stable',previous_ca_id=NULL,revision=revision+1 WHERE singleton"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE certificate_authorities SET revoked_at=now() WHERE id=$1", target); err != nil {
			return err
		}
	default:
		return ErrLifecycleConflict
	}
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "certificate_authority", ResourceName: "控制端 CA",
		CertificateKind: "ca", CertificateSerial: auditCA.Cert.SerialNumber.Text(16), PublicFingerprint: fingerprint(auditCA.Cert), CertificateNotAfter: &auditCA.Cert.NotAfter}
	if skip != nil {
		detail.ChangeKind = "offline_workspace_skipped"
		detail.WorkspaceIdentity = node.Identity
		detail.Revision = revision
	}
	if err := m.audit.AuditEventInTx(ctx, tx, username, "pki.ca."+action, fmt.Sprint(target), detail); err != nil {
		return err
	}
	commitAttempted = true
	return tx.Commit()
}
