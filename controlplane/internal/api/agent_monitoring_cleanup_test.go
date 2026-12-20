package api

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

func TestAgentMonitoringCleanup(t *testing.T) {
	for _, combined := range []bool{false, true} {
		name := "after retirement"
		if combined {
			name = "with retirement"
		}
		t.Run(name, func(t *testing.T) {
			f := newRetirementFixture(t)
			f.service.WithMonitorObserver(f.metrics)
			ctx := t.Context()
			agent, host := f.identity.Agent.ID, f.host.ID
			if err := f.metrics.SaveMetrics(ctx, agent, inventory.Metric{CPUUsage: 10}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.metrics.BeginSmartStream(ctx, agent); err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{
				`INSERT INTO agent_disk_health_latest(agent_id,snapshot) VALUES($1,'{}')`,
				`INSERT INTO disk_health_samples(id,agent_id,host_id,device_id,policy_revision,family,observed_at,expires_at,disk)
 SELECT 1,id,host_id,repeat('a',64),1,'temperature',now(),now()+interval '1 minute','{}' FROM agents WHERE id=$1`,
				`INSERT INTO agent_metric_rollups(agent_id,bucket_at,resolution) VALUES($1,now()-interval '3 days',60),($1,now()-interval '10 days',300)`,
				`UPDATE agent_metric_samples SET sampled_at=now()-interval '1 hour',net_sent_bytes=500,net_received_bytes=50,
 net_interval_start=now()-interval '1 hour 3 seconds',net_uplink_send=1,net_uplink_recv=2 WHERE agent_id=$1`,
			} {
				if _, err := f.db.Exec(query, agent); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			traffic, err := f.metrics.DashboardTraffic(ctx, []idgen.ID{host}, now)
			if err != nil || len(traffic.Ranking) != 1 {
				t.Fatal("warm dashboard", traffic.Ranking, err)
			}
			if err := f.metrics.PrepareMetrics(ctx, agent, host); err != nil {
				t.Fatal(err)
			}
			defer f.metrics.ReleaseMetrics(agent)
			if err := f.metrics.AcceptMetric(agent, host, inventory.Metric{CPUUsage: 99}, now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.ClearRetiredMonitoring(ctx, f.admin, host, agent); !errors.Is(err, enrollment.ErrAgentLifecycleConflict) {
				t.Fatal("cleared active identity", err)
			}
			if combined {
				if _, err := f.service.RetireAndClearMonitoring(ctx, f.admin, host, agent); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := f.service.RetireAgent(ctx, f.admin, host, agent); err != nil {
					t.Fatal(err)
				}
				status, err := f.service.WebStatus(ctx, f.admin, host)
				if err != nil || !status.RetiredMonitoring {
					t.Fatal("missing cleanup choice", status, err)
				}
				if _, err := f.service.ClearRetiredMonitoring(ctx, f.member, host, agent); !errors.Is(err, pki.ErrLifecycleDenied) {
					t.Fatal(err)
				}
				token, _, err := f.service.IssueWebToken(ctx, f.admin, host, true, agent)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.ClearRetiredMonitoring(ctx, f.admin, host, agent); err != nil {
					t.Fatal(err)
				}
				status, err = f.service.WebStatus(ctx, f.admin, host)
				if err != nil || !status.Pending || status.RetiredMonitoring || status.RetiredAgentID != agent {
					t.Fatal(status, err)
				}
				if _, err := f.service.Enroll(ctx, token, enrollment.EnrollReported{}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.ClearRetiredMonitoring(ctx, f.admin, host, agent); !errors.Is(err, enrollment.ErrAgentLifecycleConflict) {
					t.Fatal("stale cleanup", err)
				}
			}
			if _, err := f.metrics.BeginSmartStream(ctx, agent); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("retired SMART stream", err)
			}
			if len(f.metrics.PendingSamples(nil, time.Time{}, now.Add(2*time.Minute))) != 0 {
				t.Fatal("pending samples retained")
			}
			if err := f.metrics.FlushMetrics(ctx, now.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"agent_metric_samples", "agent_metric_latest", "agent_metric_rollups", "agent_disk_health_latest", "disk_health_samples", "agent_smart_streams"} {
				var count int
				if err := f.db.QueryRow("SELECT count(*) FROM "+table+" WHERE agent_id=$1", agent).Scan(&count); err != nil || count != 0 {
					t.Fatal(table, count, err)
				}
			}
			traffic, err = f.metrics.DashboardTraffic(ctx, []idgen.ID{host}, now)
			if err != nil || len(traffic.Ranking) != 0 {
				t.Fatal("stale traffic", traffic.Ranking, err)
			}
			var n int
			if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE target=$1 AND action IN ('agent.retired','agent.monitoring_cleanup')", agent).Scan(&n); err != nil || n != 2 {
				t.Fatal("audit", n, err)
			}
		})
	}
}

func TestAgentMonitoringCleanupPreservesEarlierIdentity(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := t.Context()
	first, host := f.identity.Agent.ID, f.host.ID
	if err := f.metrics.SaveMetrics(ctx, first, inventory.Metric{CPUUsage: 25}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, host, first); err != nil {
		t.Fatal(err)
	}
	token, _, err := f.service.IssueWebToken(ctx, f.admin, host, true, first)
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.service.Enroll(ctx, token, enrollment.EnrollReported{})
	if err != nil {
		t.Fatal(err)
	}
	second := next.Agent.ID
	if err := f.metrics.SaveMetrics(ctx, second, inventory.Metric{CPUUsage: 70}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, host, second); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ClearRetiredMonitoring(ctx, f.admin, host, first); !errors.Is(err, enrollment.ErrAgentLifecycleConflict) {
		t.Fatal("older identity accepted", err)
	}
	if _, err := f.service.ClearRetiredMonitoring(ctx, f.admin, host, second); err != nil {
		t.Fatal(err)
	}
	var kept string
	if err := f.db.QueryRow("SELECT string_agg(agent_id, ',') FROM agent_metric_samples").Scan(&kept); err != nil || kept != first {
		t.Fatal(kept, err)
	}
}

func TestAgentMonitoringCleanupRollback(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := t.Context()
	id := f.identity.Agent.ID
	if err := f.metrics.SaveMetrics(ctx, id, inventory.Metric{CPUUsage: 30}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("ALTER TABLE audit_logs ADD CONSTRAINT reject_cleanup CHECK (action <> 'agent.monitoring_cleanup')"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.RetireAndClearMonitoring(ctx, f.admin, f.host.ID, id); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal(err)
	}
	var preserved bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM agents a JOIN agent_metric_samples s ON a.id=s.agent_id WHERE a.id=$1 AND revoked_at IS NULL)`, id).Scan(&preserved); err != nil || !preserved {
		t.Fatal("partial retirement", err)
	}
}
