package api

import (
	"context"
	"encoding/json"
	"fmt"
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
		if _, err := f.db.ExecContext(ctx, `INSERT INTO agent_metrics(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds) VALUES($1,$2,$3,$4,50,75,100)`, ids.NewID(), f.agentID, now.Add(-sample.ago), sample.value); err != nil {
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
	f.db.QueryRow("SELECT count(*) FROM agent_metrics WHERE sampled_at < $1", now.Add(-24*time.Hour)).Scan(&rawOld)
	f.db.QueryRow("SELECT count(*) FROM metric_rollups WHERE bucket_at < $1", now.Add(-inventory.MaxHistory)).Scan(&expired)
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
	var stats []byte
	err = f.db.QueryRow(`SELECT stats FROM metric_rollups WHERE agent_id=$1 AND resolution=300 AND bucket_at=$2`, f.agentID, now.Add(-7*24*time.Hour)).Scan(&stats)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]struct {
		Sum   float64
		Count int
	}
	if err := json.Unmarshal(stats, &data); err != nil {
		t.Fatal(err)
	}
	if data["cpu"].Sum != 90 || data["cpu"].Count != 3 {
		t.Fatal("minute aggregation lost weighted counts", fmt.Sprint(data))
	}
	if _, err := inv.History(ctx, host, now.Add(-721*time.Hour), now); err == nil {
		t.Fatal("history exceeded maximum duration")
	}
}
