package monitoralerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type stateKey struct {
	device string
	host   idgen.ID
	kind   string
}

// Evaluate runs one bounded-history evaluation. The caller owns scheduling and
// cancellation. Another panel holding the evaluation lock makes this a no-op;
// state, events, and notification enqueueing are otherwise one atomic commit.
func (s *Service) Evaluate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, evaluationLock).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	rules, err := readRules(ctx, tx)
	if err != nil {
		return err
	}
	states, err := readStates(ctx, tx)
	if err != nil {
		return err
	}
	samples, err := readObservations(ctx, tx)
	if err != nil {
		return err
	}
	hosts := make(map[idgen.ID]struct{}, len(samples)+len(states))
	for host := range samples {
		hosts[host] = struct{}{}
	}
	for key := range states {
		hosts[key.host] = struct{}{}
	}
	effective := make(map[idgen.ID][]Rule, len(hosts))
	for host := range hosts {
		hostRules, err := readHostRules(ctx, tx, host, rules)
		if err != nil {
			return err
		}
		for _, rule := range hostRules {
			effective[host] = append(effective[host], rule.Rule)
		}
	}
	ruleByKind := make(map[string]Rule, len(rules))
	for _, rule := range rules {
		ruleByKind[rule.Kind] = rule
	}
	// Reconcile disappearing/replaced sources without calling them healthy.
	for key, state := range states {
		if isSmartKind(state.Kind) {
			continue
		}
		rule := ruleByKind[state.Kind]
		for _, candidate := range effective[state.HostID] {
			if candidate.Kind == state.Kind {
				rule = candidate
			}
		}
		sample, present := samples[state.HostID]
		reason := ""
		if !rule.Enabled || state.RuleVersion != rule.Version {
			reason = "policy_changed"
		} else if !present {
			reason = "source_removed"
		} else if state.AgentID != sample.AgentID {
			reason = "source_changed"
		}
		if reason == "" {
			continue
		}
		if state.IncidentID != nil {
			if err := s.endIncident(ctx, tx, *state.IncidentID, "closed", reason, state.LastValue, state.LastSampleAt, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitor_alert_states WHERE host_id=$1 AND kind=$2`, state.HostID, state.Kind); err != nil {
			return err
		}
		delete(states, key)
	}
	for _, sample := range samples {
		var resourceRules []Rule
		for _, rule := range effective[sample.HostID] {
			if !rule.Enabled || isSmartKind(rule.Kind) {
				continue
			}
			key := stateKey{host: sample.HostID, kind: rule.Kind}
			state := states[key]
			if state == nil {
				state = &evaluationState{HostID: sample.HostID, Kind: rule.Kind, AgentID: sample.AgentID, RuleVersion: rule.Version}
				states[key] = state
			}
			if rule.Kind == AgentDataTimeout {
				change := advance(rule, sample, state, now)
				if err := s.applyTransition(ctx, tx, rule, sample, state, change, now); err != nil {
					return err
				}
			} else {
				resourceRules = append(resourceRules, rule)
			}
		}
		if len(resourceRules) == 0 {
			continue
		}
		since := now
		for _, rule := range resourceRules {
			state := states[stateKey{host: sample.HostID, kind: rule.Kind}]
			start := rule.UpdatedAt
			if state.LastSampleAt != nil && state.LastSampleAt.After(start) {
				start = *state.LastSampleAt
			}
			if start.Before(since) {
				since = start
			}
		}
		if cutoff := now.Add(-SampleFreshness); since.Before(cutoff) {
			since = cutoff
		}
		fresh, err := readNewSamples(ctx, tx, sample, since, now)
		if err != nil {
			return err
		}
		for _, rule := range resourceRules {
			state := states[stateKey{host: sample.HostID, kind: rule.Kind}]
			for _, point := range fresh {
				change := advance(rule, point, state, now)
				if err := s.applyTransition(ctx, tx, rule, point, state, change, now); err != nil {
					return err
				}
			}
			if state.LastSampleAt == nil || state.LastSampleAt.After(now) || now.Sub(*state.LastSampleAt) > SampleFreshness {
				state.PendingSince = nil
			}
		}
	}
	if err := s.evaluateSmart(ctx, tx, rules, states, samples, effective, now); err != nil {
		return err
	}
	for _, state := range states {
		if err := saveState(ctx, tx, state, now); err != nil {
			return err
		}
	}
	if err := s.resumeMaintenance(ctx, tx, states, samples, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) applyTransition(ctx context.Context, tx *sql.Tx, rule Rule, sample observation, state *evaluationState, change *transition, now time.Time) error {
	if change == nil {
		return nil
	}
	if change.Phase == "firing" {
		id, err := s.openIncident(ctx, tx, rule, sample, *change, now)
		if err != nil {
			return err
		}
		state.IncidentID = &id
	} else {
		if err := s.endIncident(ctx, tx, *state.IncidentID, change.Phase, change.Reason, change.Value, change.SampledAt, now, change); err != nil {
			return err
		}
		state.IncidentID = nil
	}
	state.PendingSince = nil
	return nil
}

func readStates(ctx context.Context, tx *sql.Tx) (map[stateKey]*evaluationState, error) {
	rows, err := tx.QueryContext(ctx, `SELECT host_id,kind,agent_id,rule_version,pending_since,last_sample_at,last_metric_id,last_value,incident_id,device_id,smart_data
FROM monitor_alert_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[stateKey]*evaluationState{}
	for rows.Next() {
		state := &evaluationState{}
		var data []byte
		if err := rows.Scan(&state.HostID, &state.Kind, &state.AgentID, &state.RuleVersion, &state.PendingSince,
			&state.LastSampleAt, &state.LastMetricID, &state.LastValue, &state.IncidentID, &state.DeviceID, &data); err != nil {
			return nil, err
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &state.Smart); err != nil {
				return nil, err
			}
		}
		states[stateKey{host: state.HostID, kind: state.Kind, device: state.DeviceID}] = state
	}
	return states, rows.Err()
}

func saveState(ctx context.Context, tx *sql.Tx, state *evaluationState, now time.Time) error {
	var data any
	if state.Smart != nil {
		b, err := json.Marshal(state.Smart)
		if err != nil {
			return err
		}
		data = string(b)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO monitor_alert_states
(host_id,kind,agent_id,rule_version,pending_since,last_sample_at,last_metric_id,last_value,incident_id,updated_at,device_id,smart_data)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT(host_id,kind,device_id) DO UPDATE SET agent_id=EXCLUDED.agent_id,rule_version=EXCLUDED.rule_version,
pending_since=EXCLUDED.pending_since,last_sample_at=EXCLUDED.last_sample_at,last_metric_id=EXCLUDED.last_metric_id,
last_value=EXCLUDED.last_value,incident_id=EXCLUDED.incident_id,updated_at=EXCLUDED.updated_at,smart_data=EXCLUDED.smart_data`,
		state.HostID, state.Kind, state.AgentID, state.RuleVersion, state.PendingSince, state.LastSampleAt,
		state.LastMetricID, state.LastValue, state.IncidentID, now, state.DeviceID, data)
	return err
}

func readObservations(ctx context.Context, tx *sql.Tx) (map[idgen.ID]observation, error) {
	rows, err := tx.QueryContext(ctx, `SELECT h.id,h.name,a.id,a.created_at,m.sampled_at,m.cpu_usage,m.memory_usage,m.disk_usage
FROM hosts h JOIN LATERAL(SELECT id,created_at FROM agents WHERE host_id=h.id AND revoked_at IS NULL ORDER BY created_at DESC,id LIMIT 1) a ON true
LEFT JOIN agent_metric_latest m ON m.agent_id=a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	samples := map[idgen.ID]observation{}
	for rows.Next() {
		var sample observation
		if err := rows.Scan(&sample.HostID, &sample.HostName, &sample.AgentID, &sample.CreatedAt, &sample.SampledAt,
			&sample.CPU, &sample.Memory, &sample.RootDisk); err != nil {
			return nil, err
		}
		samples[sample.HostID] = sample
	}
	return samples, rows.Err()
}

func readNewSamples(ctx context.Context, tx *sql.Tx, source observation, since, now time.Time) ([]observation, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,sampled_at,cpu_usage,memory_usage,disk_usage FROM agent_metric_samples
WHERE agent_id=$1 AND sampled_at >= $2 AND sampled_at <= $3
ORDER BY sampled_at,id`, source.AgentID, since, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var samples []observation
	for rows.Next() {
		point := source
		if err := rows.Scan(&point.MetricID, &point.SampledAt, &point.CPU, &point.Memory, &point.RootDisk); err != nil {
			return nil, err
		}
		samples = append(samples, point)
	}
	return samples, rows.Err()
}
