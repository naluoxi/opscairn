package enrollment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

func unboundHost(ctx context.Context, tx *sql.Tx, hostID int64) error {
	var bound bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agents WHERE host_id=$1 AND revoked_at IS NULL)", hostID).Scan(&bound); err != nil {
		return err
	}
	if bound {
		return ErrAgentBound
	}
	return nil
}

type WebStatus struct {
	RetiredMonitoring  bool   `json:"retired_monitoring"`
	Bound              bool   `json:"bound"`
	Pending            bool   `json:"pending"`
	AgentID            string `json:"agent_id"`
	RetiredAgentID     string `json:"retired_agent_id"`
	AgentVersion       string
	AgentOS            string
	AgentArch          string
	AgentInstallMethod string
}

func (s *Service) WebStatus(ctx context.Context, actor *auth.User, hostID idgen.ID) (WebStatus, error) {
	tx, _, err := s.webTransaction(ctx, actor)
	if err != nil {
		return WebStatus{}, err
	}
	defer tx.Rollback()
	var result WebStatus
	if err := tx.QueryRowContext(ctx, `SELECT
COALESCE(active.id,''), COALESCE(active.agent_version,''), COALESCE(active.agent_os,''),
COALESCE(active.agent_arch,''), COALESCE(active.agent_install_method,''),
COALESCE((SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NOT NULL ORDER BY revoked_at DESC,created_at DESC,id DESC LIMIT 1),''),
EXISTS(SELECT 1 FROM enrollment_tokens WHERE host_id=$1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at>now())
FROM hosts AS host
LEFT JOIN LATERAL (
    SELECT id, agent_version, agent_os, agent_arch, agent_install_method
      FROM agents WHERE host_id=$1 AND revoked_at IS NULL ORDER BY created_at DESC,id LIMIT 1
) AS active ON true
WHERE host.id=$1 AND host.removed_at IS NULL`, hostID).Scan(&result.AgentID, &result.AgentVersion, &result.AgentOS, &result.AgentArch,
		&result.AgentInstallMethod, &result.RetiredAgentID, &result.Pending); err != nil {
		return WebStatus{}, err
	}
	result.Bound = result.AgentID != ""
	if !result.Bound && result.RetiredAgentID != "" {
		result.RetiredMonitoring, err = inventory.HasMonitoringData(ctx, tx, result.RetiredAgentID)
		if err != nil {
			return WebStatus{}, err
		}
	}
	return result, tx.Commit()
}

func (s *Service) webTransaction(ctx context.Context, actor *auth.User) (*sql.Tx, string, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, "", pki.ErrLifecycleDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username); err != nil {
		tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", pki.ErrLifecycleDenied
		}
		return nil, "", err
	}
	return tx, username, nil
}

func (s *Service) IssueWebToken(ctx context.Context, actor *auth.User, hostID idgen.ID, replace bool, replacement ...string) (_ string, _ time.Time, operationErr error) {
	var transaction *sql.Tx
	var commitAttempted bool
	detail := auth.AuditDetail{ActorType: "unknown", Outcome: "failed", ReasonCode: "operation_failed", ResourceType: "asset", ChangeKind: "web_enrollment"}
	actorName := "unknown"
	if actor != nil {
		actorName = actor.Username
		detail.ActorType = "user"
		detail.ActorID = actor.ID
	}
	defer func() {
		if transaction != nil {
			_ = transaction.Rollback()
		}
		if operationErr == nil {
			return
		}
		switch {
		case errors.Is(operationErr, pki.ErrLifecycleDenied):
			detail.Outcome = "denied"
			detail.ReasonCode = "access_denied"
		case errors.Is(operationErr, ErrAgentBound), errors.Is(operationErr, ErrEnrollmentPending), errors.Is(operationErr, ErrAgentLifecycleConflict), errors.Is(operationErr, ErrAgentReplacementRequired):
			detail.ReasonCode = "conflict"
		case errors.Is(operationErr, ErrAgentLifecycleInvalid):
			detail.ReasonCode = "invalid_input"
		case errors.Is(operationErr, sql.ErrNoRows):
			detail.ReasonCode = "not_found"
		case errors.Is(operationErr, auth.ErrAuditUnavailable):
			detail.Outcome = "unknown"
			detail.ReasonCode = "audit_unavailable"
		}
		if commitAttempted {
			detail.Outcome = "unknown"
			detail.ReasonCode = "storage_error"
		}
		operationErr = s.recordFailure(ctx, actorName, "agent.enrollment_token.failed", detail, operationErr)
	}()
	tx, username, err := s.webTransaction(ctx, actor)
	if err != nil {
		return "", time.Time{}, err
	}
	transaction = tx
	var name string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR UPDATE", hostID).Scan(&name); err != nil {
		return "", time.Time{}, err
	}
	detail.HostID = hostID
	detail.ResourceName = name
	detail.HostName = name
	if err := unboundHost(ctx, tx, int64(hostID)); err != nil {
		return "", time.Time{}, err
	}
	if len(replacement) > 1 || (len(replacement) == 1 && replacement[0] != "" && !validAgentID(replacement[0])) {
		return "", time.Time{}, ErrAgentLifecycleInvalid
	}
	expected := ""
	if len(replacement) == 1 {
		expected = replacement[0]
	}
	retired, _, err := latestRetiredAgent(ctx, tx, hostID)
	if err != nil {
		return "", time.Time{}, err
	}
	if retired != "" && expected == "" {
		return "", time.Time{}, ErrAgentReplacementRequired
	}
	if expected != retired {
		return "", time.Time{}, ErrAgentLifecycleConflict
	}
	if expected != "" {
		detail.AgentID, detail.ChangeKind = expected, "agent_replacement"
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM enrollment_tokens WHERE host_id=$1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at>now() FOR UPDATE", hostID)
	if err != nil {
		return "", time.Time{}, err
	}
	var previous []idgen.ID
	for rows.Next() {
		var id idgen.ID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return "", time.Time{}, err
		}
		previous = append(previous, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", time.Time{}, err
	}
	if len(previous) > 0 && !replace {
		return "", time.Time{}, ErrEnrollmentPending
	}
	for _, id := range previous {
		if _, err := tx.ExecContext(ctx, "UPDATE enrollment_tokens SET revoked_at=now() WHERE id=$1", id); err != nil {
			return "", time.Time{}, err
		}
		if err := s.audit.AuditEventInTx(ctx, tx, username, "agent.enrollment_token.revoked", fmt.Sprint(id), auth.AuditDetail{ActorType: "user", ActorID: actor.ID, HostID: hostID, TokenID: id, Outcome: "succeeded", ChangeKind: "command_replaced", ResourceType: "asset", ResourceName: name, HostName: name}); err != nil {
			return "", time.Time{}, err
		}
	}
	token, expiry, id, err := issueToken(ctx, tx, s.ids, int64(hostID), time.Now().Add(s.tokenTTL))
	if err != nil {
		return "", time.Time{}, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "agent.enrollment_token.issued", fmt.Sprint(id), auth.AuditDetail{ActorType: "user", ActorID: actor.ID, HostID: hostID, TokenID: id, AgentID: expected, ExpiresAt: &expiry, Outcome: "succeeded", ChangeKind: detail.ChangeKind, ResourceType: "asset", ResourceName: name, HostName: name}); err != nil {
		return "", time.Time{}, err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, err
	}
	return token, expiry, nil
}
