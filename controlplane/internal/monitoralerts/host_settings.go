package monitoralerts

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type HostRule struct {
	Rule
	DefaultRule     *Rule      `json:"default_rule,omitempty"`
	Inherited       bool       `json:"inherited"`
	OverrideVersion idgen.Long `json:"override_version"`
}

type HostRuleInput struct {
	Version           idgen.Long `json:"version"`
	Inherited         bool       `json:"inherited"`
	Enabled           bool       `json:"enabled"`
	Threshold         float64    `json:"threshold"`
	RecoveryThreshold float64    `json:"recovery_threshold"`
	HoldSeconds       int        `json:"hold_seconds"`
}

type Maintenance struct {
	Version      idgen.Long `json:"version"`
	Active       bool       `json:"active"`
	StartedAt    *time.Time `json:"started_at"`
	EndsAt       *time.Time `json:"ends_at"`
	EndedAt      *time.Time `json:"ended_at"`
	StartedBy    *idgen.ID  `json:"started_by"`
	OperatorName string     `json:"operator_name"`
	Reason       string     `json:"reason"`
}

type MaintenanceInput struct {
	Version idgen.Long `json:"version"`
	EndsAt  time.Time  `json:"ends_at"`
	Reason  string     `json:"reason"`
}

type HostSettings struct {
	HostID      idgen.ID    `json:"host_id"`
	HostName    string      `json:"host_name"`
	Rules       []HostRule  `json:"rules"`
	Maintenance Maintenance `json:"maintenance"`
}

// A nil host reads effective overrides once for the evaluation pass. Keep a
// removed host's policy until its last incident has been reconciled. The
// settings endpoint fetches only the authorized host, including inheritance.
func readOverrides(ctx context.Context, tx *sql.Tx, host *idgen.ID) (map[idgen.ID]map[string]HostRule, error) {
	query := `SELECT host_id,` + ruleColumns + `,inherited FROM monitor_alert_host_rules`
	var args []any
	if host != nil {
		query += " WHERE host_id=$1"
		args = append(args, *host)
	} else {
		query += ` r WHERE NOT inherited AND (
EXISTS (SELECT 1 FROM hosts h WHERE h.id=r.host_id AND h.removed_at IS NULL)
OR EXISTS (SELECT 1 FROM monitor_alert_states s WHERE s.host_id=r.host_id))`
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	overrides := make(map[idgen.ID]map[string]HostRule)
	for rows.Next() {
		var id idgen.ID
		var r HostRule
		if err := rows.Scan(&id, &r.Kind, &r.Version, &r.Enabled, &r.Threshold, &r.RecoveryThreshold,
			&r.HoldSeconds, &r.UpdatedBy, &r.UpdatedAt, &r.Inherited); err != nil {
			return nil, err
		}
		if overrides[id] == nil {
			overrides[id] = make(map[string]HostRule)
		}
		r.OverrideVersion = r.Version
		overrides[id][r.Kind] = r
	}
	return overrides, rows.Err()
}

func readHostRules(ctx context.Context, tx *sql.Tx, host idgen.ID, globals []Rule) ([]HostRule, error) {
	byHost, err := readOverrides(ctx, tx, &host)
	if err != nil {
		return nil, err
	}
	overrides := byHost[host]
	result := make([]HostRule, 0, len(globals))
	for _, global := range globals {
		r, exists := overrides[global.Kind]
		if !exists || r.Inherited {
			r = HostRule{Rule: global, Inherited: true, OverrideVersion: r.OverrideVersion}
		}
		baseline := global
		r.DefaultRule = &baseline
		result = append(result, r)
	}
	return result, nil
}

func readMaintenance(ctx context.Context, tx *sql.Tx, host idgen.ID) (Maintenance, error) {
	var m Maintenance
	err := tx.QueryRowContext(ctx, `SELECT version,ends_at>clock_timestamp() AND ended_at IS NULL,
started_at,ends_at,ended_at,started_by,operator_name,reason FROM monitor_alert_maintenance WHERE host_id=$1`, host).
		Scan(&m.Version, &m.Active, &m.StartedAt, &m.EndsAt, &m.EndedAt, &m.StartedBy, &m.OperatorName, &m.Reason)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	return m, err
}

func (s *Service) HostSettings(ctx context.Context, actor *auth.User, host idgen.ID) (HostSettings, error) {
	if actor == nil || actor.ID <= 0 || host <= 0 {
		return HostSettings{}, ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HostSettings{}, err
	}
	defer tx.Rollback()
	// The existing management lock prevents grant/role revocation from crossing
	// the authorization/read transaction. No new management permission is implied.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(140017055)`); err != nil {
		return HostSettings{}, err
	}
	var name, role string
	err = tx.QueryRowContext(ctx, `SELECT h.name,u.role FROM hosts h JOIN users u ON u.id=$1
WHERE h.id=$2 AND h.removed_at IS NULL AND u.enabled AND (u.role='admin' OR EXISTS(SELECT 1 FROM host_grants g WHERE g.user_id=u.id AND g.host_id=h.id))`, actor.ID, host).Scan(&name, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return HostSettings{}, ErrDenied
	}
	if err != nil {
		return HostSettings{}, err
	}
	globals, err := readRules(ctx, tx)
	if err != nil {
		return HostSettings{}, err
	}
	rules, err := readHostRules(ctx, tx, host, globals)
	if err != nil {
		return HostSettings{}, err
	}
	if role != "admin" {
		for i := range rules {
			rules[i].DefaultRule = nil
		}
	}
	maintenance, err := readMaintenance(ctx, tx, host)
	if err != nil {
		return HostSettings{}, err
	}
	return HostSettings{HostID: host, HostName: name, Rules: rules, Maintenance: maintenance}, tx.Commit()
}

func (s *Service) hostAdminTx(ctx context.Context, actor *auth.User, host idgen.ID) (*sql.Tx, string, string, error) {
	if actor == nil || actor.ID <= 0 || host <= 0 {
		return nil, "", "", ErrDenied
	}
	tx, err := s.manager.AdminTransaction(ctx, actor)
	if err != nil {
		return nil, "", "", err
	}
	var name, username string
	err = tx.QueryRowContext(ctx, `SELECT h.name,u.username FROM hosts h JOIN users u ON u.id=$1 WHERE h.id=$2 AND h.removed_at IS NULL AND u.enabled AND u.role='admin'`, actor.ID, host).Scan(&name, &username)
	if err == nil {
		_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, evaluationLock)
	}
	if err != nil {
		tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrDenied
		}
		return nil, "", "", err
	}
	return tx, name, username, nil
}

func (s *Service) hostAudit(ctx context.Context, tx *sql.Tx, actor *auth.User, username, action, name string, host idgen.ID, version idgen.Long, fields []string, kind string) error {
	if s.audit == nil {
		return auth.ErrAuditUnavailable
	}
	return s.audit.AuditEventInTx(ctx, tx, username, action, strconv.FormatInt(int64(host), 10), auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "asset", HostID: host,
		ResourceName: name, ResourceContext: kind, Revision: version, ChangedFields: fields,
	})
}

func (s *Service) UpdateHostRule(ctx context.Context, actor *auth.User, host idgen.ID, kind string, input HostRuleInput) (HostSettings, error) {
	valid := RuleInput{Kind: kind, Version: 1, Enabled: input.Enabled, Threshold: input.Threshold,
		RecoveryThreshold: input.RecoveryThreshold, HoldSeconds: input.HoldSeconds}
	if input.Version < 0 || !validKind(kind) || (!input.Inherited && !validRule(valid)) {
		return HostSettings{}, ErrInvalid
	}
	tx, name, username, err := s.hostAdminTx(ctx, actor, host)
	if err != nil {
		return HostSettings{}, err
	}
	defer tx.Rollback()
	globals, err := readRules(ctx, tx)
	if err != nil {
		return HostSettings{}, err
	}
	rules, err := readHostRules(ctx, tx, host, globals)
	if err != nil {
		return HostSettings{}, err
	}
	var old HostRule
	for _, r := range rules {
		if r.Kind == kind {
			old = r
		}
	}
	if old.OverrideVersion != input.Version {
		return HostSettings{}, ErrConflict
	}
	if input.Inherited {
		valid = RuleInput{Kind: kind, Version: 1, Enabled: old.Enabled, Threshold: old.Threshold, RecoveryThreshold: old.RecoveryThreshold, HoldSeconds: old.HoldSeconds}
	}
	if old.Inherited == input.Inherited && (input.Inherited || (old.Enabled == valid.Enabled && old.Threshold == valid.Threshold && old.RecoveryThreshold == valid.RecoveryThreshold && old.HoldSeconds == valid.HoldSeconds)) {
		if err := tx.Commit(); err != nil {
			return HostSettings{}, err
		}
		return s.HostSettings(ctx, actor, host)
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return HostSettings{}, err
	}
	version := old.OverrideVersion + 1
	_, err = tx.ExecContext(ctx, `INSERT INTO monitor_alert_host_rules
(host_id,kind,version,inherited,enabled,threshold,recovery_threshold,hold_seconds,updated_by,updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(host_id,kind) DO UPDATE SET version=EXCLUDED.version,
inherited=EXCLUDED.inherited,enabled=EXCLUDED.enabled,threshold=EXCLUDED.threshold,recovery_threshold=EXCLUDED.recovery_threshold,
hold_seconds=EXCLUDED.hold_seconds,updated_by=EXCLUDED.updated_by,updated_at=EXCLUDED.updated_at`, host, kind, version, input.Inherited,
		valid.Enabled, valid.Threshold, valid.RecoveryThreshold, valid.HoldSeconds, actor.ID, now)
	if err != nil {
		return HostSettings{}, err
	}
	states, err := readStates(ctx, tx)
	if err != nil {
		return HostSettings{}, err
	}
	for key, state := range states {
		if key.host == host && key.kind == kind && state.IncidentID != nil {
			if err := s.endIncident(ctx, tx, *state.IncidentID, "closed", "policy_changed", state.LastValue, state.LastSampleAt, now); err != nil {
				return HostSettings{}, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM monitor_alert_states WHERE host_id=$1 AND kind=$2`, host, kind); err != nil {
		return HostSettings{}, err
	}
	if err := s.hostAudit(ctx, tx, actor, username, "monitor.host_rule.update", name, host, version, []string{"enabled", "threshold", "recovery_threshold", "hold_seconds", "inherited"}, kind); err != nil {
		return HostSettings{}, err
	}
	if err := tx.Commit(); err != nil {
		return HostSettings{}, err
	}
	return s.HostSettings(ctx, actor, host)
}

// NotificationGate serializes maintenance changes with the entire bounded send
// and its persisted result, across Panel processes. Negative host IDs reserve a
// lock namespace separate from the existing positive management/evaluation locks.
func NotificationGate(ctx context.Context, tx *sql.Tx, host idgen.ID, exclusive bool) error {
	if host <= 0 {
		return ErrInvalid
	}
	query := `SELECT pg_advisory_xact_lock_shared($1)`
	if exclusive {
		query = `SELECT pg_advisory_xact_lock($1)`
	}
	_, err := tx.ExecContext(ctx, query, -int64(host))
	return err
}

func MaintenanceActiveTx(ctx context.Context, tx *sql.Tx, host idgen.ID) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM monitor_alert_maintenance WHERE host_id=$1 AND ended_at IS NULL AND ends_at>clock_timestamp())`, host).Scan(&active)
	return active, err
}

func (s *Service) SetMaintenance(ctx context.Context, actor *auth.User, host idgen.ID, input MaintenanceInput, end bool) (HostSettings, error) {
	if input.Version < 0 || utf8.RuneCountInString(input.Reason) > 240 || strings.ContainsFunc(input.Reason, unicode.IsControl) {
		return HostSettings{}, ErrInvalid
	}
	tx, name, username, err := s.hostAdminTx(ctx, actor, host)
	if err != nil {
		return HostSettings{}, err
	}
	defer tx.Rollback()
	if err := NotificationGate(ctx, tx, host, true); err != nil {
		return HostSettings{}, err
	}
	old, err := readMaintenance(ctx, tx, host)
	if err != nil {
		return HostSettings{}, err
	}
	if old.Version != input.Version {
		return HostSettings{}, ErrConflict
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return HostSettings{}, err
	}
	if end {
		if !old.Active {
			return HostSettings{}, ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE monitor_alert_maintenance SET ended_at=$2,version=version+1,resume_pending=true WHERE host_id=$1`, host, now)
	} else {
		if old.Active {
			return HostSettings{}, ErrConflict
		}
		// Bound an accidental permanent mute while allowing a custom maintenance.
		if !input.EndsAt.After(now) || input.EndsAt.After(now.Add(30*24*time.Hour)) {
			return HostSettings{}, ErrInvalid
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO monitor_alert_maintenance(host_id,version,started_at,ends_at,started_by,operator_name,reason)
VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(host_id) DO UPDATE SET version=EXCLUDED.version,started_at=EXCLUDED.started_at,
ends_at=EXCLUDED.ends_at,ended_at=NULL,started_by=EXCLUDED.started_by,operator_name=EXCLUDED.operator_name,reason=EXCLUDED.reason,resume_pending=true`, host, old.Version+1, now, input.EndsAt, actor.ID, username, strings.TrimSpace(input.Reason))
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE alert_webhook_deliveries d SET status='cancelled',code='maintenance',lease_token='',lease_until=NULL,updated_at=$2
FROM monitor_alert_events e WHERE e.id=d.event_id AND e.host_id=$1 AND d.status IN ('pending','sending')`, host, now)
		}
	}
	if err != nil {
		return HostSettings{}, err
	}
	action := "monitor.maintenance.start"
	if end {
		action = "monitor.maintenance.end"
	}
	reason, expires := strings.TrimSpace(input.Reason), &input.EndsAt
	if end {
		reason, expires = old.Reason, old.EndsAt
	}
	if s.audit == nil {
		return HostSettings{}, auth.ErrAuditUnavailable
	}
	if err := s.audit.AuditEventInTx(ctx, tx, username, action, strconv.FormatInt(int64(host), 10), auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "asset", HostID: host,
		ResourceName: name, Revision: old.Version + 1, Context: reason, ExpiresAt: expires,
		ChangedFields: []string{"ends_at", "reason", "maintenance"},
	}); err != nil {
		return HostSettings{}, err
	}
	if err := tx.Commit(); err != nil {
		return HostSettings{}, err
	}
	return s.HostSettings(ctx, actor, host)
}
