package enrollment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

var (
	ErrAgentLifecycleInvalid    = errors.New("Agent 生命周期参数无效")
	ErrAgentLifecycleConflict   = errors.New("Agent 身份已变化，请刷新后重试")
	ErrAgentReplacementRequired = errors.New("重新接入需要明确指定已退役的 Agent")
)

type Retirement struct {
	HostID    idgen.ID  `json:"host_id"`
	AgentID   string    `json:"agent_id"`
	RetiredAt time.Time `json:"retired_at"`
}

func validAgentID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func latestRetiredAgent(ctx context.Context, tx *sql.Tx, host idgen.ID) (string, *time.Time, error) {
	var id string
	var retired time.Time
	err := tx.QueryRowContext(ctx, `SELECT id,revoked_at FROM agents WHERE host_id=$1 AND revoked_at IS NOT NULL
ORDER BY revoked_at DESC,created_at DESC,id DESC LIMIT 1`, host).Scan(&id, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	return id, &retired, err
}

// WithActiveAgent serializes a bounded admission with identity retirement.
// fn must only admit/enqueue work, and must obey ctx; it must not hold a stream
// open for its lifetime. A retirement waits for admissions already in progress.
func (s *Service) WithActiveAgent(ctx context.Context, agentID string, fn func() error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM agents WHERE id=$1 AND revoked_at IS NULL FOR SHARE`, agentID).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCredentialInvalid
		}
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	return tx.Commit()
}

// RetireAgent permanently revokes the exact currently bound identity. Host,
// grants, SSH connections and history are untouched. The API closes transports
// only after this transaction commits; other Panels observe the database state.
func (s *Service) RetireAgent(ctx context.Context, actor *auth.User, host idgen.ID, expected string) (Retirement, error) {
	return s.retire(ctx, actor, host, expected, retireOnly)
}

type retirementMode int

const (
	retireOnly retirementMode = iota
	retireAndClear
	clearAlreadyRetired
)

func (s *Service) RetireAndClearMonitoring(ctx context.Context, actor *auth.User, host idgen.ID, expected string) (Retirement, error) {
	return s.retire(ctx, actor, host, expected, retireAndClear)
}

func (s *Service) ClearRetiredMonitoring(ctx context.Context, actor *auth.User, host idgen.ID, expected string) (Retirement, error) {
	return s.retire(ctx, actor, host, expected, clearAlreadyRetired)
}

func (s *Service) retire(ctx context.Context, actor *auth.User, host idgen.ID, expected string, mode retirementMode) (_ Retirement, operationErr error) {
	detail := auth.AuditDetail{ActorType: "unknown", Outcome: "failed", ResourceType: "asset", HostID: host,
		AgentID: expected, ChangeKind: "agent_retirement", ReasonCode: "operation_failed"}
	failureAction := "agent.retirement.failed"
	if mode != retireOnly {
		detail.ChangeKind = "agent_monitoring_cleanup"
		failureAction = "agent.monitoring_cleanup.failed"
	}
	actorName := "unknown"
	if actor != nil {
		detail.ActorType, detail.ActorID, actorName = "user", actor.ID, actor.Username
	}
	commitAttempted := false
	defer func() {
		if operationErr == nil {
			return
		}
		switch {
		case errors.Is(operationErr, pki.ErrLifecycleDenied):
			detail.Outcome, detail.ReasonCode = "denied", "access_denied"
		case errors.Is(operationErr, ErrAgentLifecycleInvalid):
			detail.ReasonCode = "invalid_input"
		case errors.Is(operationErr, ErrAgentLifecycleConflict):
			detail.ReasonCode = "conflict"
		case errors.Is(operationErr, sql.ErrNoRows):
			detail.ReasonCode = "not_found"
		case errors.Is(operationErr, auth.ErrAuditUnavailable):
			detail.Outcome, detail.ReasonCode = "unknown", "audit_unavailable"
		}
		if commitAttempted {
			detail.Outcome, detail.ReasonCode = "unknown", "storage_error"
		}
		operationErr = s.recordFailure(ctx, actorName, failureAction, detail, operationErr)
	}()
	if host <= 0 || !validAgentID(expected) {
		// Do not put invalid, arbitrarily sized client material in failure audits.
		detail.AgentID = ""
		return Retirement{}, ErrAgentLifecycleInvalid
	}
	tx, username, err := s.webTransaction(ctx, actor)
	if err != nil {
		return Retirement{}, err
	}
	defer tx.Rollback()
	actorName = username
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR UPDATE`, host).Scan(&name); err != nil {
		return Retirement{}, err
	}
	detail.ResourceName, detail.HostName = name, name
	if mode != retireOnly {
		if err := inventory.LockMonitoringCleanup(ctx, tx, expected); err != nil {
			return Retirement{}, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NULL FOR UPDATE`, host)
	if err != nil {
		return Retirement{}, err
	}
	var active []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Retirement{}, err
		}
		active = append(active, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Retirement{}, err
	}
	result := Retirement{HostID: host, AgentID: expected}
	if len(active) == 0 {
		id, at, err := latestRetiredAgent(ctx, tx, host)
		if err != nil {
			return Retirement{}, err
		}
		if id != expected || at == nil || mode == retireAndClear {
			return Retirement{}, ErrAgentLifecycleConflict
		}
		result.RetiredAt = *at
		if mode == retireOnly {
			return result, tx.Commit()
		}
	} else {
		if len(active) != 1 || active[0] != expected || mode == clearAlreadyRetired {
			return Retirement{}, ErrAgentLifecycleConflict
		}
		if err := s.revokeIdentity(ctx, tx, username, &result, detail); err != nil {
			return Retirement{}, err
		}
	}
	if mode != retireOnly {
		if err := inventory.ClearRetiredMonitoring(ctx, tx, expected); err != nil {
			return Retirement{}, err
		}
		audit := detail
		audit.Outcome, audit.ReasonCode = "succeeded", ""
		if err := s.audit.AuditEventInTx(ctx, tx, username, "agent.monitoring_cleanup", expected, audit); err != nil {
			return Retirement{}, err
		}
	}
	commitAttempted = true
	err = tx.Commit()
	if s.monitor != nil {
		if err == nil {
			s.monitor.RetireMetrics(expected)
			if mode != retireOnly {
				s.monitor.InvalidateDashboardTraffic(host)
			}
		}
		s.monitor.MonitorInventoryChanged()
	}
	return result, err
}

func (s *Service) revokeIdentity(ctx context.Context, tx *sql.Tx, username string, result *Retirement, detail auth.AuditDetail) error {
	detail.ChangeKind = "agent_retirement"
	host, expected := result.HostID, result.AgentID
	if err := tx.QueryRowContext(ctx, `UPDATE agents SET revoked_at=clock_timestamp(),updated_at=clock_timestamp()
WHERE id=$1 AND host_id=$2 AND revoked_at IS NULL RETURNING revoked_at`, expected, host).Scan(&result.RetiredAt); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE enrollment_tokens SET revoked_at=now()
WHERE host_id=$1 AND used_at IS NULL AND revoked_at IS NULL RETURNING id`, host)
	if err != nil {
		return err
	}
	var tokens []idgen.ID
	for rows.Next() {
		var id idgen.ID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		tokens = append(tokens, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, token := range tokens {
		tokenDetail := detail
		tokenDetail.Outcome, tokenDetail.TokenID = "succeeded", token
		tokenDetail.ReasonCode = ""
		if err := s.audit.AuditEventInTx(ctx, tx, username, "agent.enrollment_token.revoked", fmt.Sprint(token), tokenDetail); err != nil {
			return err
		}
	}
	detail.Outcome, detail.ReasonCode = "succeeded", ""
	return s.audit.AuditEventInTx(ctx, tx, username, "agent.retired", expected, detail)
}
