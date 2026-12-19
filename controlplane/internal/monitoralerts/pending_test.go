package monitoralerts

import (
	"database/sql"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

type pendingPoints []inventory.PendingSample

func (p pendingPoints) PendingSamples(_ []idgen.ID, start, end time.Time) []inventory.PendingSample {
	var out []inventory.PendingSample
	for _, sample := range p {
		if !sample.SampledAt.Before(start) && sample.SampledAt.Before(end) {
			out = append(out, sample)
		}
	}
	return out
}

func pendingCPU(id idgen.ID, at time.Time, cpu float64) inventory.PendingSample {
	return inventory.PendingSample{HostID: 901, AgentID: "alerts-agent-a", ID: id, SampledAt: at, CPU: cpu}
}

func TestPendingMetricsPreserveHoldAndStableIDAcrossFlush(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 10)
	f.sample(t, "alerts-agent-a", f.now.Add(-20*time.Second), 95)
	f.evaluate(t)

	// The low and the next high arrive between evaluations at the same
	// timestamp. The low commits after the snapshot but before the SQL read.
	at := f.now.Add(-7 * time.Second)
	low := pendingCPU(100, at, 70)
	high := pendingCPU(101, at, 96)
	wrong := pendingCPU(102, f.now.Add(-time.Second), 40)
	wrong.AgentID = "replaced-agent"
	foreign := pendingCPU(103, f.now.Add(-time.Second), 40)
	foreign.HostID = 902
	f.service.WithMetrics(pendingPoints{high, wrong, low, foreign, pendingCPU(104, f.now.Add(time.Minute), 40)})
	mustExec(t, f.db, `INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage)
VALUES(100,'alerts-agent-a',$1,70,0,0)`, at)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events", 0)
	var since, updated time.Time
	var last idgen.ID
	if err := f.db.QueryRow(`SELECT pending_since,last_metric_id,updated_at FROM monitor_alert_states
WHERE host_id=901 AND kind='cpu'`).Scan(&since, &last, &updated); err != nil || !since.Equal(at) || last != high.ID {
		t.Fatal("pending reset, identity or timestamp order", since, last, err)
	}
	// Moving the same points to storage must not replay them or write a
	// fresh state for a rule that did not advance.
	mustExec(t, f.db, `INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage)
VALUES(101,'alerts-agent-a',$1,96,0,0)`, at)
	f.service.WithMetrics(nil)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events", 0)
	var after time.Time
	if err := f.db.QueryRow(`SELECT updated_at FROM monitor_alert_states WHERE host_id=901 AND kind='cpu'`).Scan(&after); err != nil || !after.Equal(updated) {
		t.Fatal("unchanged alert state rewritten", after, updated, err)
	}
}

type wakingSink struct {
	*testSink
	db     *sql.DB
	counts []int
}

func (s *wakingSink) Wake() {
	count := -1
	_ = s.db.QueryRow(`SELECT count(*) FROM test_alert_outbox`).Scan(&count)
	s.counts = append(s.counts, count)
}

func TestPendingTimeoutAndWakeSurviveMissingSnapshot(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, AgentDataTimeout, 0)
	f.sample(t, "alerts-agent-b", f.now, 10)
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Minute), 10)
	sink := &wakingSink{testSink: f.sink, db: f.db}
	f.service.sink = sink
	f.evaluate(t)
	if len(sink.counts) != 1 || sink.counts[0] != 1 {
		t.Fatal("worker must wake after the firing commit", sink.counts)
	}
	mustExec(t, f.db, `UPDATE agents SET last_seen_at=now() WHERE id='alerts-agent-a'`)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'", 0)

	f.service.WithMetrics(pendingPoints{pendingCPU(100, f.now.Add(-time.Second), 50)})
	sink.fail.Store(true)
	if err := f.service.Evaluate(f.ctx); err == nil || len(sink.counts) != 1 {
		t.Fatal("rolled-back recovery woke worker", err, sink.counts)
	}
	sink.fail.Store(false)
	f.evaluate(t)
	if len(sink.counts) != 2 || sink.counts[1] != 2 {
		t.Fatal("recovery did not wake worker after commit", sink.counts)
	}
	// Simulate a crash after the recovery committed but before the minute
	// batch. The persisted latest row is older than the evaluation cursor.
	f.service = NewService(f.db, f.service.ids, f.service.manager, f.service.audit, sink)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events", 2)
	if len(sink.counts) != 2 {
		t.Fatal("idle evaluation woke worker", sink.counts)
	}
}

func TestPendingMetricIsNotEvidenceAfterRevocation(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 0)
	f.service.WithMetrics(pendingPoints{pendingCPU(100, f.now, 97)})
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_incidents WHERE state='active'", 1)
	mustExec(t, f.db, `UPDATE agents SET revoked_at=now() WHERE id='alerts-agent-a'`)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='source_removed'", 1)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'", 0)
}

type flushOnRead struct {
	*inventory.Store
	flush  func()
	before bool
}

func (p flushOnRead) PendingSamples(hosts []idgen.ID, start, end time.Time) []inventory.PendingSample {
	if p.before {
		p.flush()
	} else {
		defer p.flush()
	}
	return p.Store.PendingSamples(hosts, start, end)
}

func TestMinuteBatchCommitsInsideAlertEvaluation(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			testFlushAtSnapshot(t, when == "before")
		})
	}
}

func testFlushAtSnapshot(t *testing.T, before bool) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 5)
	store := inventory.NewStore(f.db, f.service.ids)
	const agent = "alerts-agent-a"
	if err := store.PrepareMetrics(f.ctx, agent, 901); err != nil {
		t.Fatal(err)
	}
	defer store.ReleaseMetrics(agent)
	f.service.WithMetrics(store)
	accept := func(age time.Duration, value float64) {
		t.Helper()
		if err := store.AcceptMetric(agent, 901, inventory.Metric{CPUUsage: value}, f.now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	accept(16*time.Second, 95)
	accept(8*time.Second, 97)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM agent_metric_samples", 0)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE phase='firing'", 1)

	accept(4*time.Second, 60)
	accept(time.Second, 95)
	// The first transaction statement precedes the flush. Even if the DB
	// defaults to repeatable read, later statements must see the commit
	// when the in-memory snapshot has already dropped these points.
	f.db.SetMaxIdleConns(1)
	mustExec(t, f.db, "SET default_transaction_isolation = 'repeatable read'")
	f.service.WithMetrics(flushOnRead{Store: store, before: before, flush: func() {
		if err := store.FlushMetrics(f.ctx, f.now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}})
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'", 1)
	f.service.WithMetrics(store)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM agent_metric_samples", 4)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'", 1)
	countRows(t, f.db, "SELECT count(*) FROM test_alert_outbox", 2)
}

func TestPendingStaleMetricSetsTimeoutBaselineForHostOverride(t *testing.T) {
	f := newAlertsFixture(t)
	_, err := f.service.UpdateHostRule(f.ctx, f.admin, 901, AgentDataTimeout, HostRuleInput{
		Enabled: true, Threshold: 10, RecoveryThreshold: 3, HoldSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "UPDATE monitor_alert_host_rules SET updated_at=$1", f.now.Add(-time.Hour))
	// This point is too old for a resource threshold, but the timeout hold
	// starts from the metric, not from registration an hour earlier.
	at := f.now.Add(-40 * time.Second)
	f.service.WithMetrics(pendingPoints{pendingCPU(100, at, 98)})
	f.evaluate(t)
	var since time.Time
	if err := f.db.QueryRow(`SELECT pending_since FROM monitor_alert_states
WHERE host_id=901 AND kind='agent_data_timeout'`).Scan(&since); err != nil || !since.Equal(at.Add(10*time.Second)) {
		t.Fatal("stale metric did not establish timeout window", since, err)
	}
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events", 0)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_states WHERE host_id=902", 0)
}

func TestPendingResourceWindowRejectsFutureAndRetainsBoundary(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	oldest := now.Add(-SampleFreshness)
	sources := map[idgen.ID]observation{901: {HostID: 901, AgentID: "alerts-agent-a"}}
	points := pendingPoints{
		pendingCPU(100, oldest.Add(-time.Microsecond), 98),
		pendingCPU(101, oldest, 96),
		pendingCPU(102, now, 91),
		pendingCPU(103, now.Add(time.Microsecond), 0),
	}
	recent := mergePending(sources, points, now)
	if len(recent[901]) != 2 || recent[901][0].MetricID != 101 || recent[901][1].MetricID != 102 || sources[901].MetricID != 103 {
		t.Fatal("future, stale or boundary sample handled incorrectly")
	}
}

func TestRemovedHostOverrideOnlyScansUntilStateReconciled(t *testing.T) {
	f := newAlertsFixture(t)
	_, err := f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, HostRuleInput{
		Enabled: true, Threshold: 90, RecoveryThreshold: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "UPDATE monitor_alert_host_rules SET updated_at=$1", f.now.Add(-time.Hour))
	f.service.WithMetrics(pendingPoints{pendingCPU(100, f.now, 97)})
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_incidents WHERE state='active'", 1)
	mustExec(t, f.db, `UPDATE agents SET revoked_at=now() WHERE host_id=901;
UPDATE hosts SET removed_at=now() WHERE id=901`)
	f.evaluate(t)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='source_removed'", 1)
	countRows(t, f.db, "SELECT count(*) FROM monitor_alert_states", 0)
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	overrides, err := readOverrides(f.ctx, tx, nil)
	if err != nil || len(overrides) != 0 {
		t.Fatal("retired override keeps triggering metric scans", overrides, err)
	}
}

func TestFutureReceiptFencesTimeoutBeforeAndAfterFlush(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, AgentDataTimeout, 0)
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Minute), 10)
	f.sample(t, "alerts-agent-b", f.now, 10)
	store := inventory.NewStore(f.db, f.service.ids)
	const agent = "alerts-agent-a"
	if err := store.PrepareMetrics(f.ctx, agent, 901); err != nil {
		t.Fatal(err)
	}
	defer store.ReleaseMetrics(agent)
	f.service.WithMetrics(store)
	// Panel clock is ahead. Do not use this point as proof of health or
	// fire on the older database snapshot while the point is pending.
	future := f.now.Add(time.Minute)
	if err := store.AcceptMetric(agent, 901, inventory.Metric{CPUUsage: 99}, future); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"pending", "committed"} {
		if phase == "committed" {
			if err := store.FlushMetrics(f.ctx, future.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		f.evaluate(t)
		countRows(t, f.db, "SELECT count(*) FROM monitor_alert_events WHERE host_id=901", 0)
		countRows(t, f.db, "SELECT count(*) FROM monitor_alert_states WHERE host_id=901 AND last_sample_at IS NOT NULL", 0)
	}
}
