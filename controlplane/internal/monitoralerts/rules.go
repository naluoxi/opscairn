package monitoralerts

import (
	"context"
	"database/sql"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Rule changes and evaluations use the same cross-process transaction lock.
// The authz management lock is acquired first for administrator mutations.
const evaluationLock = 140017083

type rowScanner interface {
	Scan(...any) error
}

func scanRule(row rowScanner) (Rule, error) {
	var rule Rule
	err := row.Scan(&rule.Kind, &rule.Version, &rule.Enabled, &rule.Threshold,
		&rule.RecoveryThreshold, &rule.HoldSeconds, &rule.UpdatedBy, &rule.UpdatedAt)
	return rule, err
}

const ruleColumns = `kind,version,enabled,threshold,recovery_threshold,hold_seconds,updated_by,updated_at`

func readRules(ctx context.Context, tx *sql.Tx) ([]Rule, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+ruleColumns+` FROM monitor_alert_rules ORDER BY kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := make([]Rule, 0, 4)
	for rows.Next() {
		rule, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

func (s *Service) Rules(ctx context.Context, actor *auth.User) ([]Rule, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')`, actor.ID).Scan(&allowed); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrDenied
	}
	rules, err := readRules(ctx, tx)
	if err != nil {
		return nil, err
	}
	return rules, tx.Commit()
}

func (s *Service) UpdateRule(ctx context.Context, actor *auth.User, input RuleInput) (Rule, error) {
	if actor == nil || actor.ID <= 0 {
		return Rule{}, ErrDenied
	}
	if !validRule(input) {
		return Rule{}, ErrInvalid
	}
	tx, err := s.manager.AdminTransaction(ctx, actor)
	if err != nil {
		return Rule{}, err
	}
	defer tx.Rollback()
	var username string
	if err := tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE`, actor.ID).Scan(&username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Rule{}, ErrDenied
		}
		return Rule{}, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, evaluationLock); err != nil {
		return Rule{}, err
	}
	previous, err := scanRule(tx.QueryRowContext(ctx, `SELECT `+ruleColumns+` FROM monitor_alert_rules WHERE kind=$1`, input.Kind))
	if err != nil {
		return Rule{}, err
	}
	if previous.Version != input.Version {
		return Rule{}, ErrConflict
	}
	if previous.Enabled == input.Enabled && previous.Threshold == input.Threshold &&
		previous.RecoveryThreshold == input.RecoveryThreshold && previous.HoldSeconds == input.HoldSeconds {
		return previous, tx.Commit()
	}
	rule, err := scanRule(tx.QueryRowContext(ctx, `UPDATE monitor_alert_rules
SET enabled=$2,threshold=$3,recovery_threshold=$4,hold_seconds=$5,version=version+1,updated_by=$6,updated_at=clock_timestamp()
WHERE kind=$1 RETURNING `+ruleColumns, input.Kind, input.Enabled, input.Threshold, input.RecoveryThreshold, input.HoldSeconds, actor.ID))
	if err != nil {
		return Rule{}, err
	}
	states, err := readStates(ctx, tx)
	if err != nil {
		return Rule{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT host_id FROM monitor_alert_host_rules WHERE kind=$1 AND NOT inherited`, rule.Kind)
	if err != nil {
		return Rule{}, err
	}
	overridden := map[idgen.ID]bool{}
	for rows.Next() {
		var host idgen.ID
		if err := rows.Scan(&host); err != nil {
			rows.Close()
			return Rule{}, err
		}
		overridden[host] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Rule{}, err
	}
	for _, state := range states {
		if state.Kind == rule.Kind && !overridden[state.HostID] && state.IncidentID != nil {
			if err := s.endIncident(ctx, tx, *state.IncidentID, "closed", "policy_changed", state.LastValue, state.LastSampleAt, rule.UpdatedAt); err != nil {
				return Rule{}, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM monitor_alert_states s WHERE kind=$1 AND NOT EXISTS(SELECT 1 FROM monitor_alert_host_rules r WHERE r.host_id=s.host_id AND r.kind=s.kind AND NOT r.inherited)`, rule.Kind); err != nil {
		return Rule{}, err
	}
	if s.audit == nil {
		return Rule{}, auth.ErrAuditUnavailable
	}
	names := map[string]string{
		AgentDataTimeout: "Agent 数据超时告警",
		CPU:              "CPU 使用率告警",
		Memory:           "内存使用率告警",
		RootDisk:         "根盘使用率告警",
		SmartHealth:      "磁盘总体健康告警", SmartTemperature: "磁盘温度告警",
		SmartMediaErrors: "媒体错误增长告警", SmartReallocated: "重映射增长告警", SmartPending: "待映射增长告警",
		SmartUncorrectable: "不可校正增长告警", SmartCRC: "CRC增长告警", SmartLife: "参考寿命告警", SmartSpare: "备用空间告警", SmartSelfTest: "自检失败告警",
	}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "monitor.alert_rule.update", rule.Kind, auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "system_setting",
		ResourceName: names[rule.Kind], Revision: rule.Version,
		ChangedFields: []string{"enabled", "threshold", "recovery_threshold", "hold_seconds"},
	}); err != nil {
		return Rule{}, err
	}
	return rule, tx.Commit()
}
