package monitoralerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

const (
	SmartHealth        = "smart_health"
	SmartTemperature   = "smart_temperature"
	SmartMediaErrors   = "smart_media_errors"
	SmartReallocated   = "smart_reallocated"
	SmartPending       = "smart_pending_sectors"
	SmartUncorrectable = "smart_uncorrectable"
	SmartCRC           = "smart_crc"
	SmartLife          = "smart_life"
	SmartSpare         = "smart_spare"
	SmartSelfTest      = "smart_self_test"
)

var smartMetrics = map[string]string{
	SmartTemperature: "temperature", SmartMediaErrors: "media_errors", SmartReallocated: "reallocated_sectors",
	SmartPending: "pending_sectors", SmartUncorrectable: "uncorrectable_sectors", SmartCRC: "udma_crc_errors",
	SmartLife: "remaining_life", SmartSpare: "available_spare", SmartHealth: "", SmartSelfTest: "",
}

func isSmartKind(kind string) bool { _, ok := smartMetrics[kind]; return ok }
func smartGrowth(kind string) bool {
	return kind == SmartMediaErrors || kind == SmartReallocated || kind == SmartPending || kind == SmartUncorrectable || kind == SmartCRC
}
func smartLow(kind string) bool { return kind == SmartLife || kind == SmartSpare }

func validSmartRule(r RuleInput) bool {
	if r.Version <= 0 || !finite(r.Threshold) || !finite(r.RecoveryThreshold) || r.HoldSeconds < 0 || r.HoldSeconds > 3600 {
		return false
	}
	if smartGrowth(r.Kind) {
		return r.Threshold >= 1 && r.Threshold <= 1e9 && r.Threshold == math.Trunc(r.Threshold) && r.RecoveryThreshold == 0
	}
	if smartLow(r.Kind) {
		return r.Threshold >= 0 && r.Threshold < 100 && r.RecoveryThreshold > r.Threshold && r.RecoveryThreshold <= 100
	}
	if r.Kind == SmartHealth || r.Kind == SmartSelfTest {
		return r.Threshold == 1 && r.RecoveryThreshold == 0
	}
	return r.Kind == SmartTemperature && r.Threshold > 0 && r.Threshold <= 200 && r.RecoveryThreshold >= 0 && r.RecoveryThreshold < r.Threshold
}

type smartState struct {
	Continuity      idgen.ID   `json:"continuity"`
	SamplingVersion string     `json:"sampling_version"`
	Evidence        bool       `json:"evidence"`
	PolicyRevision  idgen.Long `json:"policy_revision"`
	Counter         *string    `json:"counter,omitempty"`
	Exact           *string    `json:"exact,omitempty"`
	Unit            string     `json:"unit"`
	FreshUntil      *time.Time `json:"fresh_until,omitempty"`
	Quiet           int        `json:"quiet"`
	Broken          bool       `json:"broken"`
}

func breakSmart(state *evaluationState) {
	state.PendingSince = nil
	state.Smart.Broken = true
	state.Smart.Evidence = false
	state.Smart.Quiet = 0
	state.Smart.FreshUntil = nil
}

func smartValue(kind string, p inventory.SmartObservation) (*string, string) {
	value := ""
	unit := "count"
	if kind == SmartHealth {
		switch p.Health {
		case "critical", "warning":
			value = "1"
		case "healthy":
			value = "0"
		}
		if warning := p.Metrics["critical_warning"]; warning.Status == "ok" && warning.Value != nil {
			if n, ok := new(big.Int).SetString(*warning.Value, 10); ok && n.Sign() >= 0 {
				if n.Sign() > 0 {
					value = "1"
				}
			}
		}
	} else if kind == SmartSelfTest {
		if p.SelfTest.Status == "ok" {
			switch p.SelfTest.Outcome {
			case "passed":
				value = "0"
			case "failed":
				value = "1"
			}
		}
	} else {
		v := p.Metrics[smartMetrics[kind]]
		if v.Status != "ok" || v.Value == nil {
			return nil, ""
		}
		value = *v.Value
		if kind == SmartTemperature {
			unit = "celsius"
		} else if smartLow(kind) {
			unit = "percent"
		}
	}
	if value == "" {
		return nil, ""
	}
	return &value, unit
}

// Only new, valid observations advance a rule. The exact counter baseline is
// durable; a reset or missing interval provides neither a delta nor recovery.
func advanceSmart(rule Rule, p inventory.SmartObservation, state *evaluationState, now time.Time) *transition {
	if state.Smart == nil {
		state.Smart = &smartState{PolicyRevision: p.PolicyRevision}
	}
	smart := state.Smart
	if p.At.After(now) || p.At.Before(rule.UpdatedAt) || !p.ExpiresAt.After(now) || (p.IdentityQuality != "serial" && p.IdentityQuality != "wwn") {
		breakSmart(state)
		return nil
	}
	if state.LastSampleAt != nil && !p.At.After(*state.LastSampleAt) {
		return nil
	}
	previous := state.LastSampleAt
	gap := smart.Broken || smart.Continuity != p.Continuity || smart.SamplingVersion != p.SamplingVersion || (smart.FreshUntil != nil && p.At.After(smart.FreshUntil.Add(30*time.Second)))
	x, unit := smartValue(rule.Kind, p)
	if x == nil {
		breakSmart(state)
		return nil
	}
	n, ok := new(big.Rat).SetString(*x)
	if !ok || n.Sign() < 0 && rule.Kind != SmartTemperature {
		breakSmart(state)
		return nil
	}
	if rule.Kind == SmartTemperature && (n.Cmp(big.NewRat(-100, 1)) < 0 || n.Cmp(big.NewRat(200, 1)) > 0) {
		breakSmart(state)
		return nil
	}
	if smartLow(rule.Kind) && n.Cmp(big.NewRat(100, 1)) > 0 {
		breakSmart(state)
		return nil
	}
	state.LastSampleAt = &p.At
	smart.Continuity = p.Continuity
	smart.SamplingVersion = p.SamplingVersion
	smart.FreshUntil = &p.ExpiresAt
	smart.Broken = false
	if gap {
		state.PendingSince = nil
		smart.Quiet = 0
	}
	if smartGrowth(rule.Kind) {
		counter, ok := new(big.Int).SetString(*x, 10)
		if !ok || counter.Sign() < 0 {
			breakSmart(state)
			return nil
		}
		old := smart.Counter
		smart.Counter = x
		smart.Evidence = false
		if old == nil || previous == nil || gap {
			return nil
		}
		baseline, ok := new(big.Int).SetString(*old, 10)
		if !ok {
			return nil
		}
		delta := new(big.Int).Sub(counter, baseline)
		if delta.Sign() < 0 {
			state.PendingSince = nil
			smart.Quiet = 0
			return nil
		}
		d := delta.String()
		x = &d
		n = new(big.Rat).SetInt(delta)
		if delta.Sign() == 0 {
			smart.Quiet++
		} else {
			smart.Quiet = 0
		}
	}
	smart.Evidence = true
	smart.Exact = x
	smart.Unit = unit
	threshold, _ := new(big.Rat).SetString(strconv.FormatFloat(rule.Threshold, 'f', -1, 64))
	recovery, _ := new(big.Rat).SetString(strconv.FormatFloat(rule.RecoveryThreshold, 'f', -1, 64))
	trigger := n.Cmp(threshold) >= 0
	recovering := n.Cmp(recovery) <= 0
	if smartLow(rule.Kind) {
		trigger = n.Cmp(threshold) <= 0
		recovering = n.Cmp(recovery) >= 0
	}
	if smartGrowth(rule.Kind) {
		recovering = smart.Quiet >= 2
	}
	if state.IncidentID != nil {
		if recovering {
			return &transition{Phase: "recovered", Reason: "recovered", ExactValue: x, Unit: unit, SampledAt: &p.At}
		}
		return nil
	}
	if !trigger {
		state.PendingSince = nil
		return nil
	}
	if state.PendingSince == nil {
		state.PendingSince = &p.At
	}
	if p.At.Sub(*state.PendingSince) >= time.Duration(rule.HoldSeconds)*time.Second {
		return &transition{Phase: "firing", Reason: "threshold_exceeded", ExactValue: x, Unit: unit, SampledAt: &p.At}
	}
	return nil
}

type smartSource struct {
	agentID  string
	enabled  bool
	revision idgen.Long
	current  diskhealth.Snapshot
}

func (s *Service) evaluateSmart(ctx context.Context, tx *sql.Tx, rules []Rule, states map[stateKey]*evaluationState, samples map[idgen.ID]observation, effective map[idgen.ID][]Rule, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT h.id,h.smart_enabled,h.smart_revision,a.id,l.snapshot FROM hosts h
JOIN LATERAL(SELECT id FROM agents WHERE host_id=h.id AND revoked_at IS NULL ORDER BY created_at DESC,id LIMIT 1) a ON true
LEFT JOIN agent_disk_health_latest l ON l.agent_id=a.id`)
	if err != nil {
		return err
	}
	sources := map[idgen.ID]smartSource{}
	for rows.Next() {
		var host idgen.ID
		var source smartSource
		var data []byte
		if err := rows.Scan(&host, &source.enabled, &source.revision, &source.agentID, &data); err != nil {
			rows.Close()
			return err
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &source.current); err != nil {
				rows.Close()
				return err
			}
		}
		sources[host] = source
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for key, state := range states {
		if !isSmartKind(state.Kind) {
			continue
		}
		source, present := sources[state.HostID]
		reason := ""
		var rule Rule
		for _, r := range effective[state.HostID] {
			if r.Kind == state.Kind {
				rule = r
			}
		}
		if !rule.Enabled || state.RuleVersion != rule.Version || !source.enabled || state.Smart == nil || state.Smart.PolicyRevision != source.revision || (state.Smart != nil && state.Smart.SamplingVersion != source.current.SamplingVersion && state.LastSampleAt != nil) {
			reason = "policy_changed"
		}
		if !present {
			reason = "source_removed"
		} else if source.agentID != state.AgentID {
			reason = "source_changed"
		}
		found := false
		for _, disk := range source.current.Disks {
			if disk.ID == state.DeviceID {
				found = true
			}
		}
		if !found && state.Smart != nil {
			breakSmart(state)
		}
		if !found && source.current.Status == "ok" && !source.current.Truncated {
			reason = "source_removed"
		}
		if reason != "" {
			if state.IncidentID != nil {
				if err := s.endIncident(ctx, tx, *state.IncidentID, "closed", reason, nil, state.LastSampleAt, now); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM monitor_alert_states WHERE host_id=$1 AND kind=$2 AND device_id=$3`, state.HostID, state.Kind, state.DeviceID); err != nil {
				return err
			}
			delete(states, key)
		}
	}
	for host, source := range sources {
		if !source.enabled || source.current.PolicyRevision != int64(source.revision) {
			continue
		}
		for _, disk := range source.current.Disks {
			if disk.IdentityQuality != "serial" && disk.IdentityQuality != "wwn" {
				continue
			}
			for _, rule := range effective[host] {
				if !rule.Enabled || !isSmartKind(rule.Kind) {
					continue
				}
				key := stateKey{host: host, kind: rule.Kind, device: disk.ID}
				state := states[key]
				if state == nil {
					state = &evaluationState{
						HostID:      host,
						Kind:        rule.Kind,
						DeviceID:    disk.ID,
						AgentID:     source.agentID,
						RuleVersion: rule.Version,
						Smart:       &smartState{PolicyRevision: source.revision},
					}
					states[key] = state
				}
				family := "full"
				if rule.Kind == SmartTemperature {
					family = "temperature"
				}
				var continuity idgen.ID
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT id FROM disk_health_samples WHERE agent_id=$1 AND device_id=$2 AND policy_revision=$3 AND (family='gap' OR ($4='temperature' AND family='temperature_gap')) ORDER BY stream_generation DESC NULLS LAST,sample_sequence DESC,received_at DESC,id DESC LIMIT 1),0)`, source.agentID, disk.ID, source.revision, family).Scan(&continuity); err != nil {
					return err
				}
				if state.Smart.Continuity != continuity {
					breakSmart(state)
				}
				if disk.Status != "ok" || source.current.Status == "unavailable" || (rule.Kind == SmartTemperature && disk.TemperatureStatus != "ok" && !(source.current.SamplingVersion == "" && disk.SampledAt != nil && disk.TemperatureAt != nil && disk.SampledAt.Equal(*disk.TemperatureAt))) {
					breakSmart(state)
					continue
				}
				// At most one family stream per device; query only unseen actual
				// observations, bounded to the currently fresh sampling interval.
				start := rule.UpdatedAt
				if state.LastSampleAt != nil && state.LastSampleAt.After(start) {
					start = *state.LastSampleAt
				}
				points, err := tx.QueryContext(ctx, `SELECT disk FROM disk_health_samples WHERE host_id=$1 AND agent_id=$2 AND device_id=$3 AND policy_revision=$4 AND family=$5 AND observed_at>$6 AND observed_at<=$7 AND expires_at>$7 AND COALESCE(disk->>'sampling_version','')=$8 AND COALESCE(disk->>'continuity','0')=$9 ORDER BY observed_at,id LIMIT 200`, host, state.AgentID, disk.ID, source.revision, family, start, now, source.current.SamplingVersion, fmt.Sprint(continuity))
				if err != nil {
					return err
				}
				var observations []inventory.SmartObservation
				for points.Next() {
					var data []byte
					var p inventory.SmartObservation
					if err = points.Scan(&data); err == nil {
						err = json.Unmarshal(data, &p)
					}
					if err != nil {
						points.Close()
						return err
					}
					observations = append(observations, p)
				}
				err = points.Err()
				points.Close()
				if err != nil {
					return err
				}
				for _, p := range observations {
					change := advanceSmart(rule, p, state, now)
					sample := samples[host]
					sample.AgentID = source.agentID
					sample.DeviceID = disk.ID
					if err := s.applyTransition(ctx, tx, rule, sample, state, change, now); err != nil {
						return err
					}
				}
				if state.Smart.FreshUntil == nil || now.After(state.Smart.FreshUntil.Add(30*time.Second)) {
					breakSmart(state)
				}
			}
		}
	}
	return nil
}
