package monitoralerts

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

type stateKey struct {
	device string
	host   idgen.ID
	kind   string
}

// Collect one wakeup per transaction, including maintenance re-notifications.
type evaluationSink struct {
	NotificationSink
	enqueued bool
}

func (sink *evaluationSink) EnqueueTx(ctx context.Context, tx *sql.Tx, event Event) error {
	sink.enqueued = true
	return sink.NotificationSink.EnqueueTx(ctx, tx, event)
}

// Evaluate runs one bounded-history evaluation. The caller owns scheduling and
// cancellation. Another panel holding the evaluation lock makes this a no-op;
// state, events, and notification enqueueing are otherwise one atomic commit.
func (s Service) Evaluate(ctx context.Context) error {
	// The receiver is a copy. Only this pass wraps its sink.
	sink := &evaluationSink{NotificationSink: s.sink}
	if s.sink != nil {
		s.sink = sink
	}
	// PendingSamples runs after the first statement. A repeatable-read
	// snapshot could miss a commit that was just retired from the buffer.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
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
	overrides, err := readOverrides(ctx, tx, nil)
	if err != nil {
		return err
	}
	needMetrics, needSmart := evaluationSources(rules, overrides, states)
	if !needMetrics && !needSmart {
		if err := s.resumeMaintenance(ctx, tx, states, nil, now); err != nil {
			return err
		}
		return tx.Commit()
	}
	previous := snapshotStates(states)
	// Snapshot before reading committed rows. A concurrent flush may then
	// show up in both copies, but never disappear between them.
	var pending []inventory.PendingSample
	if needMetrics && s.metrics != nil {
		// Include clock-skewed receipts in the latest view, just like
		// agent_metric_latest. advanceTimeout rejects a future baseline.
		pending = s.metrics.PendingSamples(nil, time.Time{}, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	samples, err := readObservations(ctx, tx)
	if err != nil {
		return err
	}
	recent := mergePending(samples, pending, now)
	hosts := make(map[idgen.ID]struct{}, len(samples)+len(states))
	for host := range samples {
		hosts[host] = struct{}{}
	}
	for key := range states {
		hosts[key.host] = struct{}{}
	}
	effective := make(map[idgen.ID][]Rule, len(hosts))
	for host := range hosts {
		for _, rule := range rules {
			if override, ok := overrides[host][rule.Kind]; ok && !override.Inherited {
				rule = override.Rule
			}
			effective[host] = append(effective[host], rule)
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
		fresh, err := readNewSamples(ctx, tx, sample, recent[sample.HostID], since, now)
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
	if needSmart {
		if err := s.evaluateSmart(ctx, tx, rules, states, samples, effective, now); err != nil {
			return err
		}
	}
	for _, state := range states {
		if before, ok := previous[state]; ok && reflect.DeepEqual(before, *state) {
			continue
		}
		if err := saveState(ctx, tx, state, now); err != nil {
			return err
		}
	}
	if err := s.resumeMaintenance(ctx, tx, states, samples, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if worker, ok := sink.NotificationSink.(interface{ Wake() }); ok && sink.enqueued {
		worker.Wake()
	}
	return nil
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

// Disabled rules need no metric scans. Existing states still require a
// final reconciliation on policy, identity or device changes.
func evaluationSources(rules []Rule, overrides map[idgen.ID]map[string]HostRule, states map[stateKey]*evaluationState) (bool, bool) {
	needMetrics, needSmart := false, false
	include := func(kind string) {
		if isSmartKind(kind) {
			needSmart = true
		} else {
			needMetrics = true
		}
	}
	for _, rule := range rules {
		if rule.Enabled {
			include(rule.Kind)
		}
	}
	for _, hostRules := range overrides {
		for _, rule := range hostRules {
			if !rule.Inherited && rule.Enabled {
				include(rule.Kind)
			}
		}
	}
	for _, state := range states {
		include(state.Kind)
	}
	return needMetrics, needSmart
}

// Cursor and value pointers are replaced by the evaluator. SMART continuity
// fields are updated in place, so copy that nested record before advancing.
func snapshotStates(states map[stateKey]*evaluationState) map[*evaluationState]evaluationState {
	previous := make(map[*evaluationState]evaluationState, len(states))
	for _, state := range states {
		before := *state
		if state.Smart != nil {
			smart := *state.Smart
			before.Smart = &smart
		}
		previous[state] = before
	}
	return previous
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

// Timeouts use the newest metric, even when it is already stale. Resource
// thresholds must see every point in the freshness window, not just the last.
func mergePending(sources map[idgen.ID]observation, pending []inventory.PendingSample, now time.Time) map[idgen.ID][]observation {
	recent := make(map[idgen.ID][]observation)
	for i := range pending {
		p := &pending[i]
		source, ok := sources[p.HostID]
		if !ok || source.AgentID != p.AgentID {
			continue
		}
		point := source
		point.MetricID, point.SampledAt = p.ID, &p.SampledAt
		point.CPU, point.Memory, point.RootDisk = &p.CPU, &p.Memory, &p.Disk
		if source.SampledAt == nil || p.SampledAt.After(*source.SampledAt) ||
			(p.SampledAt.Equal(*source.SampledAt) && p.ID > source.MetricID) {
			sources[p.HostID] = point
		}
		if age := now.Sub(p.SampledAt); age >= 0 && age <= SampleFreshness {
			recent[p.HostID] = append(recent[p.HostID], point)
		}
	}
	return recent
}

func readNewSamples(ctx context.Context, tx *sql.Tx, source observation, pending []observation, since, now time.Time) ([]observation, error) {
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
	if err := rows.Err(); err != nil || len(pending) == 0 {
		return samples, err
	}
	for _, point := range pending {
		if !point.SampledAt.Before(since) {
			samples = append(samples, point)
		}
	}
	slices.SortFunc(samples, func(a, b observation) int {
		if c := a.SampledAt.Compare(*b.SampledAt); c != 0 {
			return c
		}
		return cmp.Compare(a.MetricID, b.MetricID)
	})
	return slices.CompactFunc(samples, func(a, b observation) bool { return a.MetricID == b.MetricID }), nil
}
