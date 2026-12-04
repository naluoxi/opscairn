package monitoralerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func smartPoint(at time.Time, key, value string) inventory.SmartObservation {
	return inventory.SmartObservation{
		At:              at,
		ExpiresAt:       at.Add(20 * time.Second),
		AgentID:         "alerts-agent-a",
		DeviceID:        strings.Repeat("a", 64),
		PolicyRevision:  1,
		IdentityQuality: "serial",
		Health:          "healthy",
		Metrics:         map[string]diskhealth.Value{key: {Value: &value, Status: "ok"}},
	}
}

func TestSmartExactCounterContinuity(t *testing.T) {
	now := time.Now()
	rule := Rule{Kind: SmartMediaErrors, Threshold: 1, RecoveryThreshold: 0, UpdatedAt: now.Add(-time.Hour)}
	state := &evaluationState{}
	step := func(at time.Time, v string) *transition {
		return advanceSmart(rule, smartPoint(at, "media_errors", v), state, now.Add(time.Hour))
	}
	// Samples must actually be fresh at evaluation; use a long test expiry.
	step = func(at time.Time, v string) *transition {
		p := smartPoint(at, "media_errors", v)
		p.ExpiresAt = now.Add(2 * time.Hour)
		return advanceSmart(rule, p, state, now.Add(time.Hour))
	}
	if got := step(now, "18446744073709551616"); got != nil {
		t.Fatal("initial historical error fired")
	}
	got := step(now.Add(5*time.Second), "18446744073709551617")
	if got == nil || got.Phase != "firing" || *got.ExactValue != "1" {
		t.Fatalf("exact bigint delta: %+v", got)
	}
	id := idgen.ID(1)
	state.IncidentID = &id
	if step(now.Add(5*time.Second), "18446744073709551617") != nil {
		t.Fatal("duplicate recovered")
	}
	if step(now.Add(10*time.Second), "18446744073709551617") != nil {
		t.Fatal("one quiet interval recovered")
	}
	if got := step(now.Add(15*time.Second), "18446744073709551617"); got == nil || got.Phase != "recovered" {
		t.Fatal("two quiet intervals did not recover")
	}
	state.IncidentID = nil
	if step(now.Add(20*time.Second), "18446744073709551617") != nil {
		t.Fatal("unchanged historical count re-fired")
	}
	state.IncidentID = &id
	if step(now.Add(25*time.Second), "2") != nil || state.Smart.Evidence {
		t.Fatal("counter reset supplied recovery evidence")
	}
	breakSmart(state)
	if step(now.Add(30*time.Second), "3") != nil {
		t.Fatal("gap generated delta")
	}
}

func TestSmartActualTemperatureHoldAndUnknown(t *testing.T) {
	now := time.Now()
	rule := Rule{Kind: SmartTemperature, Threshold: 60, RecoveryThreshold: 55, HoldSeconds: 10, UpdatedAt: now.Add(-time.Hour)}
	state := &evaluationState{}
	p := smartPoint(now.Add(-15*time.Second), "temperature", "65")
	p.ExpiresAt = now.Add(time.Minute)
	if advanceSmart(rule, p, state, now) != nil {
		t.Fatal("early hold")
	}
	if advanceSmart(rule, p, state, now.Add(10*time.Second)) != nil {
		t.Fatal("cached upload advanced hold")
	}
	p.At = now.Add(-5 * time.Second)
	if got := advanceSmart(rule, p, state, now); got == nil || got.Phase != "firing" {
		t.Fatal("distinct samples did not hold")
	}
	id := idgen.ID(1)
	state.IncidentID = &id
	p.At = now
	p.Metrics = nil
	if advanceSmart(rule, p, state, now) != nil {
		t.Fatal("missing temperature recovered")
	}
	p = smartPoint(now.Add(5*time.Second), "temperature", "50")
	p.ExpiresAt = now.Add(time.Hour)
	if advanceSmart(rule, p, state, now) != nil {
		t.Fatal("future sample recovered")
	}
	p.At = now
	p.ExpiresAt = now.Add(-time.Second)
	if advanceSmart(rule, p, state, now) != nil {
		t.Fatal("stale sample recovered")
	}
	p.ExpiresAt = now.Add(time.Minute)
	if got := advanceSmart(rule, p, state, now); got == nil || got.Phase != "recovered" {
		t.Fatal("new fresh recovery missing")
	}
}

func TestSmartRulesSelfTestAndLowValues(t *testing.T) {
	now := time.Now()
	for _, kind := range []string{SmartHealth, SmartSelfTest, SmartLife, SmartSpare} {
		state := &evaluationState{}
		rule := Rule{Kind: kind, Threshold: 1, RecoveryThreshold: 0, UpdatedAt: now.Add(-time.Hour)}
		p := smartPoint(now, "remaining_life", "10")
		if smartLow(kind) {
			rule.Threshold = 20
			rule.RecoveryThreshold = 25
			p.Metrics["available_spare"] = p.Metrics["remaining_life"]
		}
		if kind == SmartHealth {
			p.Health = "critical"
		}
		if kind == SmartSelfTest {
			p.SelfTest = diskhealth.SelfTest{Status: "ok", Outcome: "failed"}
		}
		if got := advanceSmart(rule, p, state, now); got == nil || got.Phase != "firing" {
			t.Fatalf("%s did not fire", kind)
		}
		id := idgen.ID(1)
		state.IncidentID = &id
		p.At = now.Add(time.Second)
		p.Health = "unknown"
		p.Metrics = nil
		p.SelfTest = diskhealth.SelfTest{Status: "not_run"}
		if advanceSmart(rule, p, state, now.Add(time.Second)) != nil {
			t.Fatalf("%s unknown recovered", kind)
		}
	}
}

func (f alertsFixture) smartRule(t *testing.T, kind string) {
	t.Helper()
	th, rec := 1.0, 0.0
	if kind == SmartTemperature {
		th, rec = 60, 55
	}
	if _, err := f.service.UpdateRule(f.ctx, f.admin, RuleInput{Kind: kind, Version: 1, Enabled: true, Threshold: th, RecoveryThreshold: rec}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, `UPDATE monitor_alert_rules SET updated_at=$2 WHERE kind=$1`, kind, f.now.Add(-time.Hour))
	mustExec(t, f.db, `UPDATE hosts SET smart_enabled=true WHERE id=901`)
}

func (f alertsFixture) smartSample(t *testing.T, device string, at time.Time, value string) {
	t.Helper()
	expires := at.Add(time.Hour)
	temperature := "42"
	snapshot := diskhealth.Snapshot{
		PolicyRevision: 1,
		Status:         "ok",
		SampledAt:      at,
		Disks: []diskhealth.Disk{{
			ID:                   device,
			Status:               "ok",
			IdentityQuality:      "serial",
			Health:               "healthy",
			FullHealth:           "healthy",
			SampledAt:            &at,
			ExpiresAt:            &expires,
			TemperatureAt:        &at,
			TemperatureExpiresAt: &expires,
			Protocol:             "NVMe",
			Metrics:              map[string]diskhealth.Value{"media_errors": {Value: &value, Status: "ok"}, "temperature": {Value: &temperature, Status: "ok"}},
		}},
	}
	snapshot.Disks[0].FullMetrics = snapshot.Disks[0].Metrics
	b, _ := json.Marshal(snapshot)
	if err := inventory.NewStore(f.db, f.service.ids).SaveSmart(f.ctx, "alerts-agent-a", b); err != nil {
		t.Fatal(err)
	}
}

func TestSmartHistoryAtomicDedupACLAndRetention(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	device := strings.Repeat("a", 64)
	f.smartSample(t, device, f.now.Add(-time.Minute), "18446744073709551616")
	f.smartSample(t, device, f.now.Add(-time.Minute), "18446744073709551616")
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples`, 2)
	// A cache re-tagged by an older Agent after an asset policy change is
	// still the same physical observation, not a new history point.
	var replay []byte
	if err := f.db.QueryRow(`SELECT snapshot FROM agent_disk_health_latest WHERE agent_id='alerts-agent-a'`).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	var snapshot diskhealth.Snapshot
	if err := json.Unmarshal(replay, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.PolicyRevision = 2
	mustExec(t, f.db, `UPDATE hosts SET smart_revision=2 WHERE id=901`)
	replay, _ = json.Marshal(snapshot)
	if err := inventory.NewStore(f.db, f.service.ids).SaveSmart(f.ctx, "alerts-agent-a", replay); err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples`, 2)
	store := inventory.NewStore(f.db, f.service.ids)
	page, err := store.SmartHistory(f.ctx, f.alice, 901, device, f.now.Add(-time.Hour), f.now.Add(time.Minute), "", 1)
	if err != nil || len(page.Items) != 1 || page.Next == "" {
		t.Fatalf("history page: %+v %v", page, err)
	}
	next, err := store.SmartHistory(f.ctx, f.alice, 901, device, f.now.Add(-time.Hour), f.now.Add(time.Minute), page.Next, 1)
	if err != nil || len(next.Items) != 1 || next.Items[0].ID == page.Items[0].ID {
		t.Fatal("unstable pagination", err)
	}
	mustExec(t, f.db, `DELETE FROM host_grants WHERE user_id=502`)
	if _, err := store.SmartDevices(f.ctx, f.alice, 901); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked grant admitted %v", err)
	}
	if _, err := store.SmartHistory(f.ctx, f.admin, 901, device, f.now.Add(-721*time.Hour), f.now, "", 200); !errors.Is(err, inventory.ErrInvalid) {
		t.Fatal("unbounded history admitted")
	}
	// Authority is received_at: old observed time alone does not expire retained data.
	mustExec(t, f.db, `UPDATE disk_health_samples SET observed_at=now()-interval '800 hours'`)
	if err := store.RetainHistory(f.ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples`, 2)
	mustExec(t, f.db, `UPDATE disk_health_samples SET received_at=now()-interval '721 hours'`)
	if err := store.RetainHistory(f.ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples`, 0)
}

func TestSmartIncidentsRestartMultiDeviceAndOutboxRollback(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	// Each upload carries the complete discovered list in production. Preserve
	// both devices when composing the synthetic fixture's current snapshot.
	f.smartSample(t, a, f.now.Add(-30*time.Second), "18446744073709551616")
	f.evaluate(t)
	f.smartSample(t, a, f.now.Add(-20*time.Second), "18446744073709551617")
	f.sink.fail.Store(true)
	if f.service.Evaluate(f.ctx) == nil {
		t.Fatal("outbox failure did not roll back")
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents`, 0)
	f.sink.fail.Store(false)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- NewService(f.db, f.service.ids, f.service.manager, f.service.audit, f.sink).Evaluate(context.Background())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 1)
	page, err := f.service.Events(f.ctx, f.alice, EventQuery{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ExactValue == nil || *page.Items[0].ExactValue != "1" || page.Items[0].DeviceID != a {
		t.Fatalf("event identity/exact value: %+v %v", page, err)
	}
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 1)
	// A replaced disk closes the old incident, without claiming recovery.
	f.smartSample(t, b, f.now.Add(-10*time.Second), "5")
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='source_removed'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'`, 0)
}

func TestSmartGapPersistedBeforeEvaluationAndBadDecimals(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	device := strings.Repeat("a", 64)
	f.smartSample(t, device, f.now.Add(-50*time.Second), "100")
	f.evaluate(t)
	var data []byte
	if err := f.db.QueryRow(`SELECT snapshot FROM agent_disk_health_latest WHERE agent_id='alerts-agent-a'`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	var snapshot diskhealth.Snapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.SampledAt = f.now.Add(-40 * time.Second)
	snapshot.Disks[0].Status = "sleeping"
	data, _ = json.Marshal(snapshot)
	store := inventory.NewStore(f.db, f.service.ids)
	if err := store.SaveSmart(f.ctx, "alerts-agent-a", data); err != nil {
		t.Fatal(err)
	}
	// No Evaluate between sleeping and next valid observation.
	f.smartSample(t, device, f.now.Add(-30*time.Second), "105")
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples WHERE family='gap'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 0)
	f.smartSample(t, device, f.now.Add(-20*time.Second), "106")
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='firing'`, 1)
	// Delayed old batch cannot replace the latest list or close its incident.
	snapshot.SampledAt = f.now.Add(-45 * time.Second)
	snapshot.Disks = nil
	data, _ = json.Marshal(snapshot)
	if err := store.SaveSmart(f.ctx, "alerts-agent-a", data); err != nil {
		t.Fatal(err)
	}
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='closed'`, 0)
	// Neither rational strings nor exponents reach PostgreSQL numeric casts.
	for i, value := range []string{"1/2", "1e99999999", "NaN", "Infinity", "-1", strings.Repeat("9", 129)} {
		at := f.now.Add(time.Duration(-15+i) * time.Second)
		expires := f.now.Add(time.Hour)
		snapshot = diskhealth.Snapshot{
			PolicyRevision: 1,
			Status:         "ok",
			SampledAt:      at,
			Disks: []diskhealth.Disk{{
				ID:                   device,
				Status:               "ok",
				Health:               "healthy",
				IdentityQuality:      "serial",
				TemperatureAt:        &at,
				TemperatureExpiresAt: &expires,
				Metrics:              map[string]diskhealth.Value{"temperature": {Status: "ok", Value: &value}},
			}},
		}
		data, _ = json.Marshal(snapshot)
		err := store.SaveSmart(f.ctx, "alerts-agent-a", data)
		if len(value) <= 128 && err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RetainHistory(f.ctx, time.Now().Add(25*time.Hour)); err != nil {
		t.Fatal("malformed value poisoned retention", err)
	}
}

func TestSmartDecimalThresholdEqualityAndExpiryGrace(t *testing.T) {
	now := time.Now()
	state := &evaluationState{}
	rule := Rule{Kind: SmartTemperature, Threshold: 60.1, RecoveryThreshold: 55.1, UpdatedAt: now.Add(-time.Hour)}
	p := smartPoint(now, "temperature", "60.1")
	if advanceSmart(rule, p, state, now) == nil {
		t.Fatal("decimal threshold equality did not fire")
	}
	id := idgen.ID(1)
	state.IncidentID = &id
	p.At = now.Add(time.Second)
	v := "55.1"
	p.Metrics["temperature"] = diskhealth.Value{Value: &v, Status: "ok"}
	if advanceSmart(rule, p, state, now.Add(time.Second)) == nil {
		t.Fatal("decimal recovery equality failed")
	}
	rule.Kind = SmartMediaErrors
	rule.Threshold = 1
	rule.RecoveryThreshold = 0
	state = &evaluationState{}
	p = smartPoint(now, "media_errors", "100")
	p.ExpiresAt = now.Add(10 * time.Second)
	if advanceSmart(rule, p, state, now) != nil {
		t.Fatal("baseline fired")
	}
	// Evaluation can observe expiry without a new observation. A normal upload
	// within the 30-second continuity tolerance must still measure growth.
	p.At = now.Add(15 * time.Second)
	p.ExpiresAt = now.Add(time.Minute)
	v = "101"
	p.Metrics["media_errors"] = diskhealth.Value{Value: &v, Status: "ok"}
	if advanceSmart(rule, p, state, now.Add(16*time.Second)) == nil {
		t.Fatal("normal expiry boundary lost growth")
	}
}

func TestSmartMaintenanceResumeAndHostRuleClosesAllDevices(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	// Preserve both device records in each complete upload.
	both := func(at time.Time, value string) {
		expires := at.Add(time.Hour)
		temperature := "42"
		metrics := map[string]diskhealth.Value{"media_errors": {Value: &value, Status: "ok"}, "temperature": {Value: &temperature, Status: "ok"}}
		d := diskhealth.Disk{
			ID:                   a,
			IdentityQuality:      "serial",
			Status:               "ok",
			Health:               "healthy",
			FullHealth:           "healthy",
			SampledAt:            &at,
			ExpiresAt:            &expires,
			TemperatureAt:        &at,
			TemperatureExpiresAt: &expires,
			Metrics:              metrics,
			FullMetrics:          metrics,
		}
		other := d
		other.ID = b
		snapshot := diskhealth.Snapshot{PolicyRevision: 1, Status: "ok", SampledAt: at, Disks: []diskhealth.Disk{d, other}}
		raw, _ := json.Marshal(snapshot)
		if err := inventory.NewStore(f.db, f.service.ids).SaveSmart(f.ctx, "alerts-agent-a", raw); err != nil {
			t.Fatal(err)
		}
	}
	both(f.now.Add(-30*time.Second), "10")
	f.evaluate(t)
	mustExec(t, f.db, `INSERT INTO monitor_alert_maintenance(host_id,version,started_at,ends_at,operator_name) VALUES(901,1,$1,$2,'test')`, f.now.Add(-time.Hour), f.now.Add(time.Hour))
	both(f.now.Add(-20*time.Second), "11")
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 2)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 0)
	mustExec(t, f.db, `UPDATE monitor_alert_maintenance SET ended_at=clock_timestamp() WHERE host_id=901`)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE reason='maintenance_ended'`, 2)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 2)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 2)
	// Use the real CAS/admin update path and verify it closes every device state.
	settings, err := f.service.HostSettings(f.ctx, f.admin, 901)
	if err != nil {
		t.Fatal(err)
	}
	var current HostRule
	for _, r := range settings.Rules {
		if r.Kind == SmartMediaErrors {
			current = r
		}
	}
	_, err = f.service.UpdateHostRule(f.ctx, f.admin, 901, SmartMediaErrors, HostRuleInput{Version: current.OverrideVersion, Enabled: false, Threshold: 1, RecoveryThreshold: 0})
	if err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 0)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='policy_changed'`, 2)
}

func TestSmartDisappearanceAndDelayedPagination(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	device := strings.Repeat("a", 64)
	store := inventory.NewStore(f.db, f.service.ids)
	f.smartSample(t, device, f.now.Add(-50*time.Second), "10")
	f.evaluate(t)
	empty := diskhealth.Snapshot{PolicyRevision: 1, Status: "ok", SampledAt: f.now.Add(-40 * time.Second), Disks: []diskhealth.Disk{}}
	b, _ := json.Marshal(empty)
	if err := store.SaveSmart(f.ctx, "alerts-agent-a", b); err != nil {
		t.Fatal(err)
	}
	f.smartSample(t, device, f.now.Add(-30*time.Second), "20")
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 0)
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples WHERE family='gap'`, 1)
	first, err := store.SmartHistory(f.ctx, f.admin, 901, device, f.now.Add(-time.Hour), f.now.Add(time.Minute), "", 1)
	if err != nil || first.Next == "" {
		t.Fatal("missing first page", err)
	}
	// A legal fixed 720h window may have started >720h ago by the next page.
	// Its cursor remains usable; the SQL receipt cutoff still enforces 720h.
	page, err := store.SmartHistory(f.ctx, f.admin, 901, device, f.now.Add(-720*time.Hour-2*time.Minute), f.now.Add(-2*time.Minute), first.Next, 200)
	if err != nil {
		t.Fatal("fixed-window pagination expired early", err)
	}
	if len(page.Items) != 0 {
		t.Fatal("page ignored fixed end time")
	}
}

func TestSmartRetentionKeepsEachContinuitySegment(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	device := strings.Repeat("a", 64)
	at := f.now.Add(-25 * time.Hour).UTC().Truncate(5 * time.Minute)
	for config := 0; config < 2; config++ {
		for segment := 0; segment < 2; segment++ {
			for i := 0; i < 5; i++ {
				p := smartPoint(at.Add(time.Duration(config*50+segment*25+i*5)*time.Second), "temperature", "42")
				p.Family = "temperature"
				p.SamplingVersion = strings.Repeat(fmt.Sprint(config+1), 64)
				p.Continuity = idgen.ID(segment)
				data, _ := json.Marshal(p)
				mustExec(t, f.db, `INSERT INTO disk_health_samples(id,host_id,agent_id,device_id,policy_revision,family,observed_at,received_at,expires_at,disk) VALUES($1,901,'alerts-agent-a',$2,1,'temperature',$3,$3,$4,$5)`, f.service.ids.NewID(), device, p.At, p.ExpiresAt, string(data))
			}
		}
	}
	if err := inventory.NewStore(f.db, f.service.ids).RetainHistory(f.ctx, f.now); err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples`, 8)
	countRows(t, f.db, `SELECT count(*) FROM (SELECT disk->>'sampling_version',disk->>'continuity' FROM disk_health_samples GROUP BY 1,2 HAVING count(*)=2) d`, 4)
}

func TestSmartGapInvalidatesFullEvidenceBeforeTemperatureOnlyResume(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	device := strings.Repeat("a", 64)
	store := inventory.NewStore(f.db, f.service.ids)
	f.smartSample(t, device, f.now.Add(-50*time.Second), "10")
	f.evaluate(t)
	f.smartSample(t, device, f.now.Add(-40*time.Second), "11")
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 1)
	mustExec(t, f.db, `INSERT INTO monitor_alert_maintenance(host_id,version,started_at,ends_at,operator_name) VALUES(901,1,$1,$2,'test')`, f.now.Add(-time.Hour), time.Now().Add(time.Hour))
	f.smartSample(t, device, f.now.Add(-35*time.Second), "12") // Unseen full point before the gap.
	var raw []byte
	if err := f.db.QueryRow(`SELECT snapshot FROM agent_disk_health_latest WHERE agent_id='alerts-agent-a'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var snapshot diskhealth.Snapshot
	_ = json.Unmarshal(raw, &snapshot)
	snapshot.SampledAt = f.now.Add(-30 * time.Second)
	snapshot.Disks[0].Status = "sleeping"
	raw, _ = json.Marshal(snapshot)
	if err := store.SaveSmart(f.ctx, "alerts-agent-a", raw); err != nil {
		t.Fatal(err)
	}
	// Fresh light temperature with the old full sample does not repair the gap.
	snapshot.SampledAt = f.now.Add(-20 * time.Second)
	snapshot.Disks[0].Status = "ok"
	snapshot.Disks[0].TemperatureAt = &snapshot.SampledAt
	raw, _ = json.Marshal(snapshot)
	if err := store.SaveSmart(f.ctx, "alerts-agent-a", raw); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, `UPDATE monitor_alert_maintenance SET ended_at=clock_timestamp() WHERE host_id=901`)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE reason='maintenance_ended'`, 0)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'`, 0)
}

func TestSmartSourceReplacementBetweenObservationQueries(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	device := strings.Repeat("a", 64)
	f.smartSample(t, device, f.now.Add(-40*time.Second), "10")
	f.evaluate(t)
	f.smartSample(t, device, f.now.Add(-30*time.Second), "11")
	f.evaluate(t)
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	states, err := readStates(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := readRules(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	samples, err := readObservations(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if samples[901].AgentID != "alerts-agent-a" {
		t.Fatal("bad old source fixture")
	}
	// Explicit barrier: replacement commits after the first observation read,
	// before evaluateSmart's independent source query.
	mustExec(t, f.db, `UPDATE agents SET revoked_at=clock_timestamp() WHERE id='alerts-agent-a'; INSERT INTO agents(id,host_id,credential_hash) VALUES('replacement-smart-agent',901,'unused')`)
	var data []byte
	if err := f.db.QueryRow(`SELECT snapshot FROM agent_disk_health_latest WHERE agent_id='alerts-agent-a'`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, `INSERT INTO agent_disk_health_latest(agent_id,snapshot) VALUES('replacement-smart-agent',$1)`, string(data))
	effective := map[idgen.ID][]Rule{901: rules}
	if err := f.service.evaluateSmart(f.ctx, tx, rules, states, samples, effective, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='source_changed'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'`, 0)
	for key, state := range states {
		if key.host == 901 && isSmartKind(key.kind) && state.AgentID != "replacement-smart-agent" {
			t.Fatal("mixed old and new source")
		}
	}
}

func TestSmartHostAgentLockOrderAndRetirement(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartMediaErrors)
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var host idgen.ID
	if err := tx.QueryRow(`SELECT id FROM hosts WHERE id=901 FOR UPDATE`).Scan(&host); err != nil {
		t.Fatal(err)
	}
	at := f.now
	expires := at.Add(time.Hour)
	value := "42"
	d := diskhealth.Disk{
		ID:                   strings.Repeat("a", 64),
		Status:               "ok",
		Health:               "healthy",
		IdentityQuality:      "serial",
		SampledAt:            &at,
		ExpiresAt:            &expires,
		TemperatureAt:        &at,
		TemperatureExpiresAt: &expires,
		Metrics:              map[string]diskhealth.Value{"temperature": {Value: &value, Status: "ok"}},
	}
	raw, _ := json.Marshal(diskhealth.Snapshot{PolicyRevision: 1, Status: "ok", SampledAt: at, Disks: []diskhealth.Disk{d}})
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	go func() { done <- inventory.NewStore(f.db, f.service.ids).SaveSmart(ctx, "alerts-agent-a", raw) }()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	waiting := false
	for !waiting {
		select {
		case <-ctx.Done():
			t.Fatal("ingestion never waited on Host lock")
		case <-ticker.C:
		}
		if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%SELECT h.id FROM hosts h WHERE h.id=%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	// Host-locked lifecycle writer must acquire Agent immediately; an outer
	// Agent share lock around SaveSmart would make NOWAIT fail here.
	var agent string
	if err := tx.QueryRow(`SELECT id FROM agents WHERE id='alerts-agent-a' FOR UPDATE NOWAIT`).Scan(&agent); err != nil {
		t.Fatal("inverted Agent lock", err)
	}
	if _, err := tx.Exec(`UPDATE agents SET revoked_at=clock_timestamp() WHERE id=$1`, agent); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples`, 0)
	countRows(t, f.db, `SELECT count(*) FROM agent_disk_health_latest`, 0)
}

func TestLegacyWireCannotRenewCachedTemperature(t *testing.T) {
	f := newAlertsFixture(t)
	f.smartRule(t, SmartTemperature)
	mustExec(t, f.db, `UPDATE monitor_alert_rules SET hold_seconds=10 WHERE kind='smart_temperature'`)
	at := f.now.Add(-40 * time.Second)
	expires := f.now.Add(time.Hour)
	value := "65"
	d := diskhealth.Disk{
		ID:                   strings.Repeat("a", 64),
		IdentityQuality:      "serial",
		Status:               "ok",
		Health:               "healthy",
		SampledAt:            &at,
		TemperatureAt:        &at,
		ExpiresAt:            &expires,
		TemperatureExpiresAt: &expires,
		Metrics:              map[string]diskhealth.Value{"temperature": {Value: &value, Status: "ok"}},
	}
	snapshot := diskhealth.Snapshot{PolicyRevision: 1, Status: "ok", SampledAt: at, Disks: []diskhealth.Disk{d}}
	store := inventory.NewStore(f.db, f.service.ids)
	raw, _ := json.Marshal(snapshot)
	if err := store.SaveSmart(f.ctx, "alerts-agent-a", raw); err != nil {
		t.Fatal(err)
	}
	f.evaluate(t)
	light := f.now.Add(-20 * time.Second)
	snapshot.SampledAt = light
	snapshot.Disks[0].TemperatureAt = &light
	// Baseline 18e783a wire: no sampling_version, no temperature_status. A
	// missing-temperature light result can retain 65 yet renew temperature_at.
	raw, _ = json.Marshal(snapshot)
	if err := store.SaveSmart(f.ctx, "alerts-agent-a", raw); err != nil {
		t.Fatal(err)
	}
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples WHERE family='temperature'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM disk_health_samples WHERE family='temperature_gap'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 0)
}
