package api

import (
	"context"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/proto"
)

func TestMonitoringRetention(t *testing.T) {
	f := newTerminalFixture(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ids, _ := idgen.New(989)
	inv := inventory.NewStore(f.db, ids)
	if err := inv.SaveMetrics(ctx, f.agentID, inventory.Metric{CPUUsage: 25, MemoryUsage: 50, DiskUsage: 75, UptimeSecs: 100, Details: &agentv1.HostDetails{
		Swap: &agentv1.MemoryStats{UsedPercent: 12}, ConnectionCount: proto.Uint32(8), Load: &agentv1.LoadStats{Load1: 0.5, Load5: 1, Load15: 2},
	}}); err != nil {
		t.Fatal(err)
	}
	var details []byte
	if err := f.db.QueryRow("SELECT details FROM agent_metric_latest WHERE agent_id=$1", f.agentID).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if len(details) == 0 {
		t.Fatal("latest extended snapshot not persisted")
	}
	now := time.Now().UTC().Truncate(5 * time.Minute)
	// Old data, minute tier, near transition, and expired records.
	samples := []struct {
		ago   time.Duration
		value float64
	}{
		{31 * 24 * time.Hour, 99}, {8 * 24 * time.Hour, 10}, {8*24*time.Hour - 3*time.Second, 30},
		{2 * 24 * time.Hour, 20}, {2*24*time.Hour - 3*time.Second, 40},
		{7*24*time.Hour - 2*time.Minute, 10}, {7*24*time.Hour - 2*time.Minute - 3*time.Second, 20}, {7*24*time.Hour - time.Minute, 60},
	}
	for _, sample := range samples {
		if _, err := f.db.ExecContext(ctx, `INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage) VALUES($1,$2,$3,$4,50,75)`, ids.NewID(), f.agentID, now.Add(-sample.ago), sample.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := inv.RetainHistory(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := inv.RetainHistory(ctx, now); err != nil {
		t.Fatal("retention must be repeatable:", err)
	}
	var rawOld, expired int
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_samples WHERE sampled_at < $1", now.Add(-24*time.Hour)).Scan(&rawOld); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_rollups WHERE bucket_at < $1", now.Add(-inventory.MaxHistory)).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if rawOld != 0 || expired != 0 {
		t.Fatal("old records were not removed")
	}
	host, err := f.inv.HostIDByAgent(ctx, f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	points, err := inv.History(ctx, host, now.Add(-9*24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[float64]bool{}
	for _, point := range points {
		seen[point.Values["cpu"]] = true
	}
	if !seen[20] || !seen[30] {
		t.Fatalf("weighted summaries incorrect: %v", seen)
	}
	// Advance 5 min: the near-week minute rows become five-minute rows.
	if err := inv.RetainHistory(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var sum float64
	var count int
	err = f.db.QueryRow(`SELECT cpu_sum,cpu_count FROM agent_metric_rollups WHERE agent_id=$1 AND resolution=300 AND bucket_at=$2`, f.agentID, now.Add(-7*24*time.Hour)).Scan(&sum, &count)
	if err != nil || sum != 90 || count != 3 {
		t.Fatalf("minute aggregation: sum=%v count=%d err=%v", sum, count, err)
	}
	if _, err := inv.History(ctx, host, now.Add(-721*time.Hour), now); err == nil {
		t.Fatal("history exceeded maximum duration")
	}
}

func TestMonitoringNumericHistoryTiers(t *testing.T) {
	db, inv, _ := publishedFixture(t)
	ctx := t.Context()
	const agent = "agent-private"
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(5 * time.Minute)
	end := base.Add(5 * time.Minute)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,disk_mount,swap,partial_recv,net_recv)
VALUES(1,$1,$2,10,50,90,25,0,0,321)`, agent, base)

	save := func(delay time.Duration, cpu, root float64, d *agentv1.HostDetails) {
		t.Helper()
		d.System = &agentv1.SystemInfo{Os: "linux", CpuModel: "fixture CPU"}
		if err := inv.SaveMetrics(ctx, agent, inventory.Metric{CPUUsage: cpu, MemoryUsage: 50, DiskUsage: root, Details: d}); err != nil {
			t.Fatal(err)
		}
		// SaveMetrics uses database time. Move just that committed sample to
		// the test clock and assert it shared the snapshot's timestamp.
		result, err := db.ExecContext(ctx, `UPDATE agent_metric_samples s SET sampled_at=$2
FROM agent_metric_latest l WHERE s.agent_id=$1 AND l.agent_id=s.agent_id AND s.sampled_at=l.sampled_at`, agent, base.Add(delay))
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("samples sharing the latest timestamp: %d, %v", n, err)
		}
	}
	save(time.Second, 30, 10, &agentv1.HostDetails{
		Swap: &agentv1.MemoryStats{UsedPercent: 40}, Load: &agentv1.LoadStats{}, ConnectionCount: proto.Uint32(0),
		Disks:          []*agentv1.DiskStats{{Used: 75, Total: 100}},
		NetworkUplinks: &agentv1.NetworkUplinkStats{SendRate: proto.Float64(0), RecvRate: proto.Float64(10)},
	})
	save(2*time.Second, 50, 20, &agentv1.HostDetails{
		TcpConnectionCount: proto.Uint32(0),
		UdpConnectionCount: proto.Uint32(9),
		NetworkUplinks:     &agentv1.NetworkUplinkStats{SendRate: proto.Float64(20)},
	})
	save(time.Minute, 90, 60, &agentv1.HostDetails{
		TcpConnectionCount: proto.Uint32(4),
		Disks:              []*agentv1.DiskStats{{Total: 100}},
	})

	check := func(want []int, cpu, disk, maximum float64) {
		t.Helper()
		private, err := inv.History(ctx, 1, base, end)
		if err != nil || len(private) != len(want) {
			t.Fatalf("private history: %+v, %v", private, err)
		}
		for i, n := range want {
			if private[i].Samples["cpu"] != n {
				t.Fatalf("unexpected sample count in bucket %d: %+v", i, private[i])
			}
		}
		p := private[0]
		if p.Values["cpu"] != cpu || p.Minimum["cpu"] != 10 || p.Maximum["cpu"] != maximum ||
			p.Values["disk"] != disk || p.Values["swap"] != 20 || p.Samples["swap"] != 2 ||
			p.Values["net_recv"] != 321 || p.Values["net_uplink_recv"] != 10 || p.Samples["net_uplink_send"] != 1 {
			t.Fatalf("incorrect private statistics: %+v", p)
		}
		for _, key := range []string{"load1", "load5", "load15", "connections", "net_uplink_send"} {
			if p.Samples[key] != 1 || p.Values[key] != 0 {
				t.Fatalf("recorded zero lost for %s: %+v", key, p)
			}
		}
		if p.Samples["udp_connections"] != 1 || p.Values["udp_connections"] != 9 {
			t.Fatalf("unexpected UDP statistics: %+v", p)
		}
		if len(private) == 1 {
			if p.Samples["tcp_connections"] != 2 || p.Values["tcp_connections"] != 2 ||
				p.Minimum["tcp_connections"] != 0 || p.Maximum["tcp_connections"] != 4 {
				t.Fatalf("unexpected five-minute TCP statistics: %+v", p)
			}
		} else if p.Samples["tcp_connections"] != 1 || p.Values["tcp_connections"] != 0 ||
			private[1].Samples["tcp_connections"] != 1 || private[1].Values["tcp_connections"] != 4 ||
			private[1].Samples["udp_connections"] != 0 {
			t.Fatalf("missing and zero connections confused: %+v", private)
		}
		for _, key := range []string{"processes", "disk_mount", "partial_send", "partial_recv"} {
			if _, exists := p.Values[key]; exists {
				t.Fatalf("unexpected private metric %s", key)
			}
		}

		public, err := inv.PublicHistory(ctx, "fixture-public", base, end)
		if err != nil || len(public) != len(want) {
			t.Fatalf("public history: %+v, %v", public, err)
		}
		first := public[0].Values
		if len(first) != 4 || first["cpu"] != cpu || first["net_uplink_send"] != 10 || first["net_uplink_recv"] != 5 {
			t.Fatalf("incorrect public projection: %+v", public)
		}
		if _, ok := first["disk"]; ok {
			t.Fatal("missing mount data became a usable percentage")
		}
		if len(public) == 2 {
			if percent, ok := public[1].Values["disk"]; !ok || percent != 0 {
				t.Fatal("valid empty mount lost its recorded zero")
			}
		}
	}
	retain := func(at time.Time) {
		t.Helper()
		if err := inv.RetainHistory(ctx, at); err != nil {
			t.Fatal(err)
		}
	}

	check([]int{3, 1}, 30, 40, 50)
	exec("ALTER TABLE agent_metric_rollups ADD CONSTRAINT fail_archive CHECK (cpu_sum < 0)")
	if err := inv.RetainHistory(ctx, base.Add(25*time.Hour)); err == nil {
		t.Fatal("expected numeric archive write to fail")
	}
	var raw int
	if err := db.QueryRow("SELECT count(*) FROM agent_metric_samples").Scan(&raw); err != nil || raw != 4 {
		t.Fatalf("raw history did not survive rollback: %d, %v", raw, err)
	}
	exec("ALTER TABLE agent_metric_rollups DROP CONSTRAINT fail_archive")
	retain(base.Add(25 * time.Hour))
	check([]int{3, 1}, 30, 40, 50)
	retain(base.Add(8 * 24 * time.Hour))
	check([]int{4}, 45, 45, 90)

	// An older sample reaches an existing five-minute bucket. Each source
	// row must contribute once even when the worker is run again.
	save(time.Minute+time.Second, 70, 50, &agentv1.HostDetails{})
	retain(base.Add(8 * 24 * time.Hour))
	retain(base.Add(8 * 24 * time.Hour))
	check([]int{5}, 50, 46, 90)
	retain(base.Add(31 * 24 * time.Hour))
	points, err := inv.History(ctx, 1, base, end)
	if err != nil || len(points) != 0 {
		t.Fatalf("expired history: %+v, %v", points, err)
	}
	var model string
	if err := db.QueryRow(`SELECT details->'system'->>'cpu_model' FROM agent_metric_latest WHERE agent_id=$1`, agent).Scan(&model); err != nil || model != "fixture CPU" {
		t.Fatalf("latest snapshot after expiry: %q, %v", model, err)
	}
}

func TestMonitoringSampleFailureKeepsSnapshot(t *testing.T) {
	db, inv, _ := publishedFixture(t)
	ctx := t.Context()
	const agent = "agent-private"
	var before time.Time
	if err := db.QueryRow("SELECT last_seen_at FROM agents WHERE id=$1", agent).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE agent_metric_samples ADD CONSTRAINT fail_sample CHECK (cpu_usage < 70)"); err != nil {
		t.Fatal(err)
	}
	err := inv.SaveMetrics(ctx, agent, inventory.Metric{CPUUsage: 75, Details: &agentv1.HostDetails{
		System: &agentv1.SystemInfo{Hostname: "rejected"},
	}})
	if err == nil {
		t.Fatal("expected history insert to fail")
	}
	var seen time.Time
	var hostname string
	var samples int
	err = db.QueryRow(`SELECT a.last_seen_at,l.details->'system'->>'hostname',
(SELECT count(*) FROM agent_metric_samples WHERE agent_id=a.id)
FROM agents a JOIN agent_metric_latest l ON l.agent_id=a.id WHERE a.id=$1`, agent).Scan(&seen, &hostname, &samples)
	if err != nil || !seen.Equal(before) || hostname != "private-name" || samples != 0 {
		t.Fatalf("partial sample commit: seen=%v hostname=%q samples=%d err=%v", seen, hostname, samples, err)
	}
}
