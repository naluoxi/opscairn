package monitoralerts

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func alertsDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("monitor alerts validation requires isolated PostgreSQL")
		}
		t.Skip("no temporary PostgreSQL configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || cfg.Database != "opscairn_ci" {
		t.Fatal("monitor alerts tests require the isolated loopback opscairn_ci database")
	}
	admin := stdlib.OpenDB(*cfg)
	name := "opscairn_alerts_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Error("temporary alerts database cleanup failed", err)
		}
		admin.Close()
	})
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return db
}

type testSink struct {
	fail atomic.Bool
}

func (sink *testSink) EnqueueTx(ctx context.Context, tx *sql.Tx, event Event) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO test_alert_outbox(event_id,phase) VALUES($1,$2)`, event.ID, event.Phase); err != nil {
		return err
	}
	if sink.fail.Load() {
		return errors.New("test outbox unavailable")
	}
	return nil
}

type failingAuditor struct{}

func (failingAuditor) AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error {
	return auth.ErrAuditUnavailable
}

type alertsFixture struct {
	db      *sql.DB
	service *Service
	sink    *testSink
	admin   *auth.User
	alice   *auth.User
	ctx     context.Context
	now     time.Time
}

func newAlertsFixture(t *testing.T) alertsFixture {
	t.Helper()
	db := alertsDB(t)
	mustExec(t, db, `INSERT INTO users(id,username,password_hash,role) VALUES
(501,'alerts-admin','unused','admin'),(502,'alerts-alice','unused','user');
INSERT INTO hosts(id,name) VALUES(901,'alerts-host-a'),(902,'alerts-host-b'),(903,'ssh-only');
INSERT INTO host_grants(user_id,host_id) VALUES(502,901);
INSERT INTO agents(id,host_id,credential_hash,created_at) VALUES
('alerts-agent-a',901,'unused-a',now()-interval '1 hour'),('alerts-agent-b',902,'unused-b',now()-interval '1 hour');
CREATE TABLE test_alert_outbox(event_id BIGINT PRIMARY KEY REFERENCES monitor_alert_events(id),phase TEXT NOT NULL)`)
	ids, err := idgen.New(88)
	if err != nil {
		t.Fatal(err)
	}
	auditor := auth.NewService(db, time.Hour, 4, ids)
	manager := authz.NewService(db, auditor, ids)
	sink := &testSink{}
	f := alertsFixture{db: db, service: NewService(db, ids, manager, auditor, sink), sink: sink, ctx: context.Background(),
		admin: &auth.User{ID: 501, Username: "forged display name", Role: "user", Enabled: true},
		alice: &auth.User{ID: 502, Username: "alerts-alice", Role: "admin", Enabled: true}}
	if err := db.QueryRow(`SELECT clock_timestamp()`).Scan(&f.now); err != nil {
		t.Fatal(err)
	}
	return f
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("count %d, want %d: %v", got, want, err)
	}
}

func (f alertsFixture) configure(t *testing.T, kind string, hold int) Rule {
	t.Helper()
	threshold, recovery := 90.0, 80.0
	if kind == AgentDataTimeout {
		threshold, recovery = 10, 3
	}
	rule, err := f.service.UpdateRule(f.ctx, f.admin, RuleInput{Kind: kind, Version: 1, Enabled: true,
		Threshold: threshold, RecoveryThreshold: recovery, HoldSeconds: hold})
	if err != nil {
		t.Fatal(err)
	}
	// Test time passes through explicitly timestamped committed rows, not sleeps.
	// Production uses the rule's real update time and the database clock.
	mustExec(t, f.db, `UPDATE monitor_alert_rules SET updated_at=$2 WHERE kind=$1`, kind, f.now.Add(-time.Hour))
	return rule
}

func (f alertsFixture) sample(t *testing.T, agent string, at time.Time, value float64) {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO agent_metrics(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds)
VALUES($1,$2,$3,$4,$4,$4,1)`, f.service.ids.NewID(), agent, at, value); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO agent_metric_latest(agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds)
VALUES($1,$2,$3,$3,$3,1) ON CONFLICT(agent_id) DO UPDATE SET sampled_at=EXCLUDED.sampled_at,
cpu_usage=EXCLUDED.cpu_usage,memory_usage=EXCLUDED.memory_usage,disk_usage=EXCLUDED.disk_usage`, agent, at, value); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (f alertsFixture) evaluate(t *testing.T) {
	t.Helper()
	if err := f.service.Evaluate(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultsAndCurrentAdministratorAuthorization(t *testing.T) {
	f := newAlertsFixture(t)
	rules, err := f.service.Rules(f.ctx, f.admin)
	if err != nil || len(rules) != 14 {
		t.Fatalf("rules: %#v %v", rules, err)
	}
	for _, rule := range rules {
		if rule.Enabled || rule.Version != 1 {
			t.Fatalf("default rule enabled or versioned incorrectly: %#v", rule)
		}
	}
	if _, err := f.service.Rules(f.ctx, f.alice); !errors.Is(err, ErrDenied) {
		t.Fatalf("forged actor role admitted: %v", err)
	}
	if _, err := f.service.UpdateRule(f.ctx, f.alice, RuleInput{Kind: CPU, Version: 1, Threshold: 90, RecoveryThreshold: 80}); !errors.Is(err, ErrDenied) {
		t.Fatalf("non-administrator write admitted: %v", err)
	}
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 0)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_states`, 0)
}

func TestRestartDedupRecoveryAndAtomicOutbox(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 10)
	f.sample(t, "alerts-agent-a", f.now.Add(-15*time.Second), 95)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 0)
	// A new service has no in-memory evaluation state.
	f.service = NewService(f.db, f.service.ids, f.service.manager, f.service.audit, f.sink)
	f.sample(t, "alerts-agent-a", f.now.Add(-4*time.Second), 96)
	f.evaluate(t)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='firing'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 1)
	// A stale zero is not a healthy sample and cannot end the incident.
	mustExec(t, f.db, `UPDATE agent_metric_latest SET sampled_at=$1,cpu_usage=0 WHERE agent_id='alerts-agent-a'`, f.now.Add(-time.Minute))
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 1)
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Second), 75)
	f.sink.fail.Store(true)
	if err := f.service.Evaluate(f.ctx); err == nil {
		t.Fatal("outbox failure did not roll back recovery")
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 1)
	f.sink.fail.Store(false)
	f.evaluate(t)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='recovered'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 2)
}

func TestIntermediateLowAndEqualTimestampMetricsBreakHold(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 10)
	f.sample(t, "alerts-agent-a", f.now.Add(-20*time.Second), 95)
	f.evaluate(t)
	// Both samples land between evaluations. The latest alone would hide low.
	f.sample(t, "alerts-agent-a", f.now.Add(-10*time.Second), 70)
	f.sample(t, "alerts-agent-a", f.now.Add(-2*time.Second), 95)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 0)
	// DISTINCT sampled_at is insufficient: different metrics may share a DB timestamp.
	f.sample(t, "alerts-agent-a", f.now.Add(-2*time.Second), 70)
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Second), 95)
	f.evaluate(t)
	var pending time.Time
	if err := f.db.QueryRow(`SELECT pending_since FROM monitor_alert_states WHERE host_id=901 AND kind='cpu'`).Scan(&pending); err != nil || !pending.Equal(f.now.Add(-time.Second)) {
		t.Fatalf("same-timestamp low was skipped: %v %v", pending, err)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 0)
}

func TestMultiPanelEvaluationAndLockContention(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 0)
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Second), 95)
	otherIDs, err := idgen.New(89)
	if err != nil {
		t.Fatal(err)
	}
	other := NewService(f.db, otherIDs, f.service.manager, f.service.audit, f.sink)
	var workers sync.WaitGroup
	errors := make(chan error, 12)
	for i := range 12 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			service := f.service
			if i%2 == 0 {
				service = other
			}
			errors <- service.Evaluate(f.ctx)
		}()
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 1)
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, evaluationLock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, time.Second)
	defer cancel()
	if err := f.service.Evaluate(ctx); err != nil {
		t.Fatalf("another panel's lock should skip rather than wait: %v", err)
	}
}

func TestRuleCASPolicyClosureAndAuditRollback(t *testing.T) {
	f := newAlertsFixture(t)
	rule := f.configure(t, CPU, 0)
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Second), 95)
	f.evaluate(t)
	unchanged, err := f.service.UpdateRule(f.ctx, f.admin, RuleInput{Kind: CPU, Version: rule.Version,
		Enabled: true, Threshold: 90, RecoveryThreshold: 80, HoldSeconds: 0})
	if err != nil || unchanged.Version != rule.Version {
		t.Fatalf("no-op save changed policy: %#v %v", unchanged, err)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events`, 1)
	input := RuleInput{Kind: CPU, Version: rule.Version, Enabled: false, Threshold: 90, RecoveryThreshold: 80, HoldSeconds: 0}
	f.service.audit = failingAuditor{}
	if _, err := f.service.UpdateRule(f.ctx, f.admin, input); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatalf("audit failure was not propagated: %v", err)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_rules WHERE kind='cpu' AND enabled AND version=2`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 1)
	f.service.audit = auth.NewService(f.db, time.Hour, 4, f.service.ids)
	updated, err := f.service.UpdateRule(f.ctx, f.admin, input)
	if err != nil || updated.Version != rule.Version+1 || updated.Enabled {
		t.Fatalf("rule update: %#v %v", updated, err)
	}
	if _, err := f.service.UpdateRule(f.ctx, f.admin, input); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS accepted: %v", err)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='policy_changed'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'`, 0)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_states WHERE kind='cpu'`, 0)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 2)
	countRows(t, f.db, `SELECT count(*) FROM audit_logs WHERE action='monitor.alert_rule.update' AND actor='alerts-admin'`, 2)
}

func TestRemovedSourceClosesWithoutRecovery(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 0)
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Second), 95)
	f.evaluate(t)
	mustExec(t, f.db, `UPDATE agents SET revoked_at=now() WHERE id='alerts-agent-a'`)
	f.evaluate(t)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='source_removed'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='recovered'`, 0)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='closed'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_states WHERE host_id=901`, 0)
}

func TestTimeoutSourceChangesAndACLBeforePagination(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, AgentDataTimeout, 0)
	// Heartbeat freshness cannot hide missing metric data.
	mustExec(t, f.db, `UPDATE agents SET last_seen_at=now()`)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='firing' AND reason='data_timeout' AND sampled_at IS NULL`, 2)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_states WHERE host_id=903`, 0)
	page, err := f.service.Events(f.ctx, f.alice, EventQuery{State: "active", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].HostID != 901 || page.NextBeforeID != nil {
		t.Fatalf("ACL must precede LIMIT/cursor: %#v %v", page, err)
	}
	all, err := f.service.Events(f.ctx, f.admin, EventQuery{Limit: 1})
	if err != nil || len(all.Items) != 1 || all.NextBeforeID == nil {
		t.Fatalf("admin first page: %#v %v", all, err)
	}
	next, err := f.service.Events(f.ctx, f.admin, EventQuery{BeforeID: *all.NextBeforeID, Limit: 1})
	if err != nil || len(next.Items) != 1 || next.Items[0].ID >= all.Items[0].ID {
		t.Fatalf("event cursor did not move: %#v %v", next, err)
	}
	f.sample(t, "alerts-agent-a", f.now.Add(-time.Second), 20)
	f.evaluate(t)
	page, err = f.service.Events(f.ctx, f.alice, EventQuery{State: "closed"})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("closed incident should show both transition facts: %#v %v", page, err)
	}
	for _, event := range page.Items {
		if event.IncidentState != "recovered" || event.HostID != 901 {
			t.Fatalf("incident state or ACL missing: %#v", event)
		}
	}
	mustExec(t, f.db, `DELETE FROM host_grants WHERE user_id=502`)
	page, err = f.service.Events(f.ctx, f.alice, EventQuery{})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("revoked host grant still reads events: %#v %v", page, err)
	}
	mustExec(t, f.db, `UPDATE agents SET revoked_at=now() WHERE id='alerts-agent-b';
INSERT INTO agents(id,host_id,credential_hash) VALUES('replacement-b',902,'replacement-b')`)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE phase='closed' AND reason='source_changed'`, 1)
	mustExec(t, f.db, `UPDATE agents SET revoked_at=now() WHERE id='replacement-b'`)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_states WHERE host_id=902`, 0)
	mustExec(t, f.db, `UPDATE users SET enabled=false WHERE id=502`)
	if _, err := f.service.Events(f.ctx, f.alice, EventQuery{}); !errors.Is(err, ErrDenied) {
		t.Fatalf("disabled user can read: %v", err)
	}
}
