package monitoralerts

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func hostRule(t *testing.T, settings HostSettings, kind string) HostRule {
	t.Helper()
	for _, rule := range settings.Rules {
		if rule.Kind == kind {
			return rule
		}
	}
	t.Fatal("rule missing", kind)
	return HostRule{}
}

func TestHostOverrideInheritanceIsolationAndAuthorization(t *testing.T) {
	f := newAlertsFixture(t)
	global := f.configure(t, CPU, 0)
	settings, err := f.service.HostSettings(f.ctx, f.alice, 901)
	if err != nil || !hostRule(t, settings, CPU).Inherited {
		t.Fatal("default inheritance", err)
	}
	if _, err := f.service.HostSettings(f.ctx, f.alice, 902); !errors.Is(err, ErrDenied) {
		t.Fatal("other host disclosed", err)
	}
	input := HostRuleInput{Version: 0, Enabled: true, Threshold: 70, RecoveryThreshold: 60}
	if _, err := f.service.UpdateHostRule(f.ctx, f.alice, 901, CPU, input); !errors.Is(err, ErrDenied) {
		t.Fatal("reader modified rule", err)
	}
	settings, err = f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, input)
	if err != nil {
		t.Fatal(err)
	}
	override := hostRule(t, settings, CPU)
	if override.Inherited || override.OverrideVersion != 1 || override.Threshold != 70 {
		t.Fatal(override)
	}
	if _, err := f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, input); !errors.Is(err, ErrConflict) {
		t.Fatal("stale version accepted", err)
	}
	mustExec(t, f.db, `UPDATE monitor_alert_host_rules SET updated_at=$1`, f.now.Add(-time.Hour))
	f.sample(t, "alerts-agent-a", f.now, 75)
	f.sample(t, "alerts-agent-b", f.now, 95)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE state='active'`, 2)
	_, err = f.service.UpdateRule(f.ctx, f.admin, RuleInput{Kind: CPU, Version: global.Version, Enabled: true, Threshold: 98, RecoveryThreshold: 80})
	if err != nil {
		t.Fatal(err)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=901 AND state='active'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=902 AND state='closed'`, 1)
	settings, err = f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, HostRuleInput{Version: 1, Inherited: true})
	if err != nil {
		t.Fatal(err)
	}
	rule := hostRule(t, settings, CPU)
	if !rule.Inherited || rule.OverrideVersion != 2 || rule.Threshold != 98 {
		t.Fatal(rule)
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=901 AND state='closed' AND close_reason='policy_changed'`, 1)
	if _, err := f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, input); !errors.Is(err, ErrConflict) {
		t.Fatal("ABA override accepted", err)
	}
	mustExec(t, f.db, `DELETE FROM host_grants WHERE user_id=502`)
	if _, err := f.service.HostSettings(f.ctx, f.alice, 901); !errors.Is(err, ErrDenied) {
		t.Fatal("revoked reader allowed", err)
	}
	mustExec(t, f.db, `UPDATE users SET role='user' WHERE id=501`)
	if _, err := f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{EndsAt: time.Now().Add(time.Hour)}, false); !errors.Is(err, ErrDenied) {
		t.Fatal("revoked admin allowed", err)
	}
}

func TestMaintenanceRealStateFlapsAndResumeAcrossInstances(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 0)
	f.sample(t, "alerts-agent-a", f.now, 95)
	f.evaluate(t)
	settings, err := f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{EndsAt: time.Now().Add(time.Hour), Reason: "planned update"}, false)
	if err != nil || !settings.Maintenance.Active || settings.Maintenance.OperatorName != "alerts-admin" {
		t.Fatal(settings, err)
	}
	// A real recovery and re-trigger inside the mute are retained as facts.
	f.sample(t, "alerts-agent-a", time.Now(), 50)
	f.evaluate(t)
	f.sample(t, "alerts-agent-a", time.Now(), 96)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=901 AND state='recovered'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=901 AND state='active'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE notification_suppressed`, 2)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 1)
	settings, err = f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{Version: settings.Maintenance.Version}, true)
	if err != nil || settings.Maintenance.Active {
		t.Fatal(settings, err)
	}
	// Re-created services represent separate Panel lifetimes; the shared DB,
	// not a process-local flag, owns deduplication and pending resume work.
	ids, err := idgen.New(89)
	if err != nil {
		t.Fatal(err)
	}
	other := NewService(f.db, ids, f.service.manager, f.service.audit, f.sink)
	var wg sync.WaitGroup
	errors := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			service := f.service
			if i%2 == 0 {
				service = other
			}
			errors <- service.Evaluate(context.Background())
		}(i)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE reason='maintenance_ended'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 2)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=901 AND state='active'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM audit_logs WHERE action LIKE 'monitor.maintenance.%' AND detail->>'context'='planned update' AND detail->>'actor_id'='501'`, 2)
}

func TestHostOverrideSourceRemovalUsesEffectiveRule(t *testing.T) {
	f := newAlertsFixture(t)
	// The global default stays disabled. A host override is the active policy,
	// including when its Agent disappears from the current observations.
	_, err := f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, HostRuleInput{
		Enabled: true, Threshold: 70, RecoveryThreshold: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.sample(t, "alerts-agent-a", time.Now(), 95)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=901 AND state='active'`, 1)
	mustExec(t, f.db, `UPDATE agents SET revoked_at=now() WHERE id='alerts-agent-a'`)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_incidents WHERE host_id=901 AND state='closed' AND close_reason='source_removed'`, 1)
}

func TestMaintenanceExpiryWaitsForFreshEvidenceAndDoesNotReplayRecovery(t *testing.T) {
	f := newAlertsFixture(t)
	f.configure(t, CPU, 0)
	f.sample(t, "alerts-agent-a", f.now, 95)
	f.evaluate(t)
	if _, err := f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{EndsAt: time.Now().Add(time.Hour)}, false); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, `UPDATE monitor_alert_maintenance SET ends_at=clock_timestamp()`)
	mustExec(t, f.db, `UPDATE monitor_alert_states SET last_sample_at=now()-interval '2 minutes'`)
	mustExec(t, f.db, `UPDATE agent_metric_samples SET sampled_at=now()-interval '2 minutes'`)
	mustExec(t, f.db, `UPDATE agent_metric_latest SET sampled_at=now()-interval '2 minutes'`)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE reason='maintenance_ended'`, 0)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_maintenance WHERE resume_pending`, 1)
	f.sample(t, "alerts-agent-a", time.Now(), 96)
	f.evaluate(t)
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE reason='maintenance_ended'`, 1)
	settings, err := f.service.HostSettings(f.ctx, f.admin, 901)
	if err != nil {
		t.Fatal(err)
	}
	settings, err = f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{Version: settings.Maintenance.Version, EndsAt: time.Now().Add(time.Hour)}, false)
	if err != nil {
		t.Fatal(err)
	}
	f.sample(t, "alerts-agent-a", time.Now(), 50)
	f.evaluate(t)
	if _, err := f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{Version: settings.Maintenance.Version}, true); err != nil {
		t.Fatal(err)
	}
	f.evaluate(t)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_events WHERE reason='maintenance_ended'`, 1)
	countRows(t, f.db, `SELECT count(*) FROM test_alert_outbox`, 2)
}

func TestHostMutationsValidationAndAuditRollback(t *testing.T) {
	f := newAlertsFixture(t)
	for _, input := range []HostRuleInput{{Threshold: 101, RecoveryThreshold: 80}, {Threshold: 70, RecoveryThreshold: 70}, {Threshold: 70, RecoveryThreshold: 60, HoldSeconds: -1}} {
		if _, err := f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, input); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid rule", err)
		}
	}
	for _, input := range []MaintenanceInput{{EndsAt: time.Now().Add(-time.Hour)}, {EndsAt: time.Now().Add(31 * 24 * time.Hour)}, {EndsAt: time.Now().Add(time.Hour), Reason: "bad\nreason"}} {
		if _, err := f.service.SetMaintenance(f.ctx, f.admin, 901, input, false); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid maintenance", err)
		}
	}
	f.service.audit = failingAuditor{}
	if _, err := f.service.UpdateHostRule(f.ctx, f.admin, 901, CPU, HostRuleInput{Threshold: 70, RecoveryThreshold: 60}); err == nil {
		t.Fatal("missing audit accepted")
	}
	if _, err := f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{EndsAt: time.Now().Add(time.Hour)}, false); err == nil {
		t.Fatal("missing audit accepted")
	}
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_host_rules`, 0)
	countRows(t, f.db, `SELECT count(*) FROM monitor_alert_maintenance`, 0)
}

func TestMaintenanceUnicodeReasonAuditPreservesFullLimit(t *testing.T) {
	f := newAlertsFixture(t)
	reason := strings.Repeat("维", 240)
	if _, err := f.service.SetMaintenance(f.ctx, f.admin, 901, MaintenanceInput{EndsAt: time.Now().Add(time.Hour), Reason: reason}, false); err != nil {
		t.Fatal(err)
	}
	var saved string
	if err := f.db.QueryRow(`SELECT detail->>'context' FROM audit_logs WHERE action='monitor.maintenance.start'`).Scan(&saved); err != nil || saved != reason {
		t.Fatal("full reason not audited", err)
	}
}
