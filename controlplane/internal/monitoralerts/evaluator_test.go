package monitoralerts

import (
	"math"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func testRule(kind string, hold int) Rule {
	return Rule{Kind: kind, Version: 1, Enabled: true, Threshold: 90, RecoveryThreshold: 80,
		HoldSeconds: hold, UpdatedAt: time.Unix(1000, 0)}
}

func resourcePoint(at time.Time, value float64, id idgen.ID) observation {
	return observation{SampledAt: &at, CPU: &value, Memory: &value, RootDisk: &value, MetricID: id}
}

func TestResourceDurationUsesDistinctFreshSamples(t *testing.T) {
	start := time.Unix(2000, 0)
	rule := testRule(CPU, 20)
	state := &evaluationState{}
	first := resourcePoint(start, 95, 1)
	if got := advance(rule, first, state, start); got != nil {
		t.Fatal("first sample fired before hold duration")
	}
	if got := advance(rule, first, state, start.Add(25*time.Second)); got != nil {
		t.Fatal("repeated latest sample advanced duration")
	}
	if got := advance(rule, resourcePoint(start.Add(10*time.Second), 96, 2), state, start.Add(10*time.Second)); got != nil {
		t.Fatal("second sample fired too early")
	}
	got := advance(rule, resourcePoint(start.Add(20*time.Second), 97, 3), state, start.Add(20*time.Second))
	if got == nil || got.Phase != "firing" || got.Reason != "threshold_exceeded" {
		t.Fatalf("fresh sustained samples did not fire: %#v", got)
	}
}

func TestResourceLowSampleAndGapsResetPending(t *testing.T) {
	start := time.Unix(2000, 0)
	for _, kind := range []string{CPU, Memory, RootDisk} {
		t.Run(kind, func(t *testing.T) {
			rule := testRule(kind, 20)
			state := &evaluationState{}
			advance(rule, resourcePoint(start, 95, 1), state, start)
			advance(rule, resourcePoint(start.Add(10*time.Second), 85, 2), state, start.Add(10*time.Second))
			if state.PendingSince != nil {
				t.Fatal("below-trigger sample did not reset pending")
			}
			if got := advance(rule, resourcePoint(start.Add(25*time.Second), 95, 3), state, start.Add(25*time.Second)); got != nil {
				t.Fatal("high/low/high was counted as continuous")
			}
			if got := advance(rule, resourcePoint(start.Add(56*time.Second), 95, 4), state, start.Add(56*time.Second)); got != nil {
				t.Fatal("missing sample gap was counted as continuous")
			}
			if state.PendingSince == nil || !state.PendingSince.Equal(start.Add(56*time.Second)) {
				t.Fatal("large gap did not start a new pending window")
			}
			advance(rule, resourcePoint(start.Add(56*time.Second), 95, 4), state, start.Add(87*time.Second))
			if state.PendingSince != nil {
				t.Fatal("stale latest value retained a pending window")
			}
		})
	}
}

func TestResourceRecoveryRequiresNewFreshValidSample(t *testing.T) {
	start := time.Unix(2000, 0)
	incident := idgen.ID(99)
	rule := testRule(CPU, 10)
	state := &evaluationState{IncidentID: &incident, LastSampleAt: &start, LastMetricID: 1}
	for name, sample := range map[string]observation{
		"missing": {},
		"stale":   resourcePoint(start.Add(-time.Minute), 0, 2),
		"future":  resourcePoint(start.Add(time.Minute), 0, 2),
		"nan":     resourcePoint(start.Add(time.Second), math.NaN(), 2),
		"repeat":  resourcePoint(start, 0, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if got := advance(rule, sample, state, start.Add(2*time.Second)); got != nil {
				t.Fatalf("unavailable sample declared recovery: %#v", got)
			}
		})
	}
	if got := advance(rule, resourcePoint(start.Add(3*time.Second), 85, 2), state, start.Add(3*time.Second)); got != nil {
		t.Fatal("hysteresis band recovered")
	}
	got := advance(rule, resourcePoint(start.Add(4*time.Second), 80, 3), state, start.Add(4*time.Second))
	if got == nil || got.Phase != "recovered" {
		t.Fatalf("new fresh sample at recovery threshold did not recover: %#v", got)
	}
}

func TestResourcePolicyResetAndEqualTimestampSamples(t *testing.T) {
	start := time.Unix(2000, 0)
	rule := testRule(CPU, 10)
	rule.UpdatedAt = start
	state := &evaluationState{}
	if got := advance(rule, resourcePoint(start.Add(-time.Second), 99, 1), state, start); got != nil || state.PendingSince != nil {
		t.Fatal("pre-policy sample started new hold duration")
	}
	advance(rule, resourcePoint(start, 99, 2), state, start)
	advance(rule, resourcePoint(start, 70, 3), state, start)
	if state.PendingSince != nil {
		t.Fatal("distinct low metric at same timestamp was skipped")
	}
	if got := advance(rule, resourcePoint(start.Add(10*time.Second), 99, 4), state, start.Add(10*time.Second)); got != nil {
		t.Fatal("equal-timestamp low value did not break continuity")
	}
}

func TestDataTimeoutAndRecoveryUseMetricAge(t *testing.T) {
	start := time.Unix(2000, 0)
	rule := testRule(AgentDataTimeout, 5)
	rule.Threshold = 10
	rule.RecoveryThreshold = 3
	rule.UpdatedAt = start
	sample := observation{CreatedAt: start}
	state := &evaluationState{}
	if got := advance(rule, sample, state, start.Add(14*time.Second)); got != nil {
		t.Fatal("no-first-sample timeout fired before threshold plus hold")
	}
	got := advance(rule, sample, state, start.Add(15*time.Second))
	if got == nil || got.Reason != "data_timeout" || got.SampledAt != nil || *got.Value != 15 {
		t.Fatalf("data timeout facts invalid: %#v", got)
	}
	incident := idgen.ID(1)
	state.IncidentID = &incident
	staleAt := start
	sample.SampledAt = &staleAt
	if got := advance(rule, sample, state, start.Add(16*time.Second)); got != nil {
		t.Fatal("old metric recovered a data timeout")
	}
	if got := advance(rule, sample, state, start.Add(time.Second)); got != nil {
		t.Fatal("moving clock/repeated sample manufactured recovery")
	}
	freshAt := start.Add(16 * time.Second)
	sample.SampledAt = &freshAt
	got = advance(rule, sample, state, start.Add(17*time.Second))
	if got == nil || got.Phase != "recovered" || *got.Value != 1 {
		t.Fatalf("new metric did not recover timeout: %#v", got)
	}
}

func TestTimeoutPolicyResetDoesNotBackdateHold(t *testing.T) {
	start := time.Unix(2000, 0)
	rule := testRule(AgentDataTimeout, 20)
	rule.Threshold = 10
	rule.RecoveryThreshold = 3
	rule.UpdatedAt = start
	sample := observation{CreatedAt: start.Add(-time.Hour)}
	state := &evaluationState{}
	if got := advance(rule, sample, state, start); got != nil {
		t.Fatal("enabling timeout retroactively satisfied hold")
	}
	if got := advance(rule, sample, state, start.Add(20*time.Second)); got == nil {
		t.Fatal("timeout did not fire after new policy hold")
	}
}

func TestTimeoutNewAlreadyStaleSampleResetsOutageWindow(t *testing.T) {
	start := time.Unix(2000, 0)
	rule := testRule(AgentDataTimeout, 60)
	rule.Threshold = 10
	rule.RecoveryThreshold = 3
	state := &evaluationState{}
	sample := observation{CreatedAt: start, SampledAt: &start}
	advance(rule, sample, state, start.Add(15*time.Second))
	newAt := start.Add(20 * time.Second)
	sample.SampledAt = &newAt
	advance(rule, sample, state, start.Add(40*time.Second))
	if got := advance(rule, sample, state, start.Add(70*time.Second)); got != nil {
		t.Fatal("new but already stale sample retained the previous outage window")
	}
	if got := advance(rule, sample, state, start.Add(90*time.Second)); got == nil {
		t.Fatal("new outage did not fire after its own threshold and hold")
	}
}

func TestRuleValidation(t *testing.T) {
	valid := RuleInput{Kind: CPU, Version: 1, Enabled: true, Threshold: 90, RecoveryThreshold: 80, HoldSeconds: 60}
	for name, mutate := range map[string]func(*RuleInput){
		"unknown kind":   func(v *RuleInput) { v.Kind = "filesystem" },
		"no version":     func(v *RuleInput) { v.Version = 0 },
		"infinite":       func(v *RuleInput) { v.Threshold = math.Inf(1) },
		"nan":            func(v *RuleInput) { v.RecoveryThreshold = math.NaN() },
		"zero trigger":   func(v *RuleInput) { v.Threshold = 0 },
		"over percent":   func(v *RuleInput) { v.Threshold = 101 },
		"no hysteresis":  func(v *RuleInput) { v.RecoveryThreshold = v.Threshold },
		"negative lower": func(v *RuleInput) { v.RecoveryThreshold = -1 },
		"negative hold":  func(v *RuleInput) { v.HoldSeconds = -1 },
		"unbounded hold": func(v *RuleInput) { v.HoldSeconds = 3601 },
	} {
		t.Run(name, func(t *testing.T) {
			input := valid
			mutate(&input)
			if validRule(input) {
				t.Fatal("invalid rule accepted")
			}
		})
	}
	for _, input := range []RuleInput{valid,
		{Kind: RootDisk, Version: 1, Threshold: 100, RecoveryThreshold: 0, HoldSeconds: 0},
		{Kind: AgentDataTimeout, Version: 1, Threshold: 10, RecoveryThreshold: 1, HoldSeconds: 3600},
	} {
		if !validRule(input) {
			t.Fatalf("valid rule rejected: %#v", input)
		}
	}
}
