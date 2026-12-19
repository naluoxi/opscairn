package monitoralerts

import (
	"math"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type observation struct {
	DeviceID  string
	HostID    idgen.ID
	HostName  string
	AgentID   string
	CreatedAt time.Time
	SampledAt *time.Time
	CPU       *float64
	Memory    *float64
	RootDisk  *float64
	MetricID  idgen.ID
}

type evaluationState struct {
	DeviceID     string
	Smart        *smartState
	HostID       idgen.ID
	Kind         string
	AgentID      string
	RuleVersion  idgen.Long
	PendingSince *time.Time
	LastSampleAt *time.Time
	LastMetricID idgen.ID
	LastValue    *float64
	IncidentID   *idgen.ID
}

type transition struct {
	ExactValue *string
	Unit       string
	Phase      string
	Reason     string
	Value      *float64
	SampledAt  *time.Time
}

func validKind(kind string) bool {
	return isSmartKind(kind) || kind == AgentDataTimeout || kind == CPU || kind == Memory || kind == RootDisk
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func validRule(input RuleInput) bool {
	if isSmartKind(input.Kind) {
		return validSmartRule(input)
	}
	if !validKind(input.Kind) || input.Version <= 0 || input.HoldSeconds < 0 || input.HoldSeconds > 3600 ||
		!finite(input.Threshold) || !finite(input.RecoveryThreshold) || input.RecoveryThreshold >= input.Threshold {
		return false
	}
	if input.Kind == AgentDataTimeout {
		return input.Threshold >= 10 && input.Threshold <= 3600 && input.RecoveryThreshold >= 1
	}
	return input.Threshold > 0 && input.Threshold <= 100 && input.RecoveryThreshold >= 0
}

func seconds(value float64) time.Duration {
	return time.Duration(value * float64(time.Second))
}

func advance(rule Rule, sample observation, state *evaluationState, now time.Time) *transition {
	if rule.Kind == AgentDataTimeout {
		return advanceTimeout(rule, sample, state, now)
	}
	return advanceResource(rule, sample, state, now)
}

func advanceResource(rule Rule, sample observation, state *evaluationState, now time.Time) *transition {
	var value *float64
	switch rule.Kind {
	case CPU:
		value = sample.CPU
	case Memory:
		value = sample.Memory
	case RootDisk:
		value = sample.RootDisk
	}
	if sample.SampledAt == nil || sample.SampledAt.Before(rule.UpdatedAt) || sample.SampledAt.After(now) || now.Sub(*sample.SampledAt) > SampleFreshness ||
		value == nil || !finite(*value) || *value < 0 || *value > 100 {
		state.PendingSince = nil
		return nil
	}
	if state.LastSampleAt != nil {
		if sample.SampledAt.Before(*state.LastSampleAt) || (sample.SampledAt.Equal(*state.LastSampleAt) && sample.MetricID <= state.LastMetricID) {
			return nil
		}
	}
	if state.LastSampleAt != nil && sample.SampledAt.Sub(*state.LastSampleAt) > SampleFreshness {
		state.PendingSince = nil
	}
	state.LastSampleAt = sample.SampledAt
	state.LastMetricID = sample.MetricID
	state.LastValue = value
	if state.IncidentID != nil {
		if *value <= rule.RecoveryThreshold {
			return &transition{Phase: "recovered", Reason: "recovered", Value: value, SampledAt: sample.SampledAt}
		}
		return nil
	}
	if *value < rule.Threshold {
		state.PendingSince = nil
		return nil
	}
	if state.PendingSince == nil {
		state.PendingSince = sample.SampledAt
	}
	// Only the timestamps of distinct, fresh accepted samples advance this
	// window. Polling one high latest value repeatedly cannot make it fire.
	if sample.SampledAt.Sub(*state.PendingSince) >= time.Duration(rule.HoldSeconds)*time.Second {
		return &transition{Phase: "firing", Reason: "threshold_exceeded", Value: value, SampledAt: sample.SampledAt}
	}
	return nil
}

func advanceTimeout(rule Rule, sample observation, state *evaluationState, now time.Time) *transition {
	baseline := sample.CreatedAt
	if sample.SampledAt != nil {
		baseline = *sample.SampledAt
	}
	// The state and event may have committed before their sample. After an
	// unclean shutdown the older database snapshot must not move time back.
	if state.LastSampleAt != nil && (sample.SampledAt == nil || sample.SampledAt.Before(*state.LastSampleAt)) {
		sample.SampledAt = state.LastSampleAt
		baseline = *state.LastSampleAt
	}
	if baseline.After(now) {
		state.PendingSince = nil
		return nil
	}
	age := now.Sub(baseline).Seconds()
	value := &age
	newSample := sample.SampledAt != nil && (state.LastSampleAt == nil || sample.SampledAt.After(*state.LastSampleAt))
	if newSample {
		state.LastSampleAt = sample.SampledAt
	}
	state.LastValue = value
	if state.IncidentID != nil {
		// Heartbeats, a moving clock, and re-reading an old metric cannot prove
		// recovery. A newly accepted, sufficiently fresh metric can.
		if newSample && age <= rule.RecoveryThreshold {
			return &transition{Phase: "recovered", Reason: "recovered", Value: value, SampledAt: sample.SampledAt}
		}
		return nil
	}
	if age < rule.Threshold {
		state.PendingSince = nil
		return nil
	}
	// A newly accepted metric breaks the old outage even if the evaluator
	// first sees it after it has already become stale. Derive the current
	// outage window from that metric every time, including after restarts.
	since := baseline.Add(seconds(rule.Threshold))
	if since.Before(rule.UpdatedAt) {
		since = rule.UpdatedAt
	}
	state.PendingSince = &since
	if now.Sub(*state.PendingSince) >= time.Duration(rule.HoldSeconds)*time.Second {
		return &transition{Phase: "firing", Reason: "data_timeout", Value: value, SampledAt: sample.SampledAt}
	}
	return nil
}
