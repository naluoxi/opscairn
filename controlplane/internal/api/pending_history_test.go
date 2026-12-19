package api

import (
	"database/sql"
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"google.golang.org/protobuf/proto"
)

func pendingHistoryFixture(t *testing.T) (*sql.DB, *inventory.Store) {
	t.Helper()
	db, inv, _ := publishedFixture(t)
	if _, err := db.Exec("DELETE FROM agent_metric_latest"); err != nil {
		t.Fatal(err)
	}
	if err := inv.PrepareMetrics(t.Context(), "agent-private", 1); err != nil {
		t.Fatal(err)
	}
	return db, inv
}

func TestPendingHistoryAcrossCommit(t *testing.T) {
	db, inv := pendingHistoryFixture(t)
	ctx := t.Context()
	const agent = "agent-private"
	// Both 599 and 600 target buckets yield 144s here. Use the previous bucket and
	// a minute boundary within it, away from either edge.
	end := time.Now().UTC()
	start := end.Add(-24*time.Hour + 5*time.Minute)
	bucket := end.Truncate(144 * time.Second).Add(-144 * time.Second)
	boundary := bucket.Truncate(time.Minute).Add(time.Minute)
	for i, sent := range []uint64{0, 100, 350} {
		at := boundary.Add(time.Duration(i-1) * 3 * time.Second)
		details := uplinkDetails(true, uplink("wan", sent, []uint64{0, 50, math.MaxUint64}[i]))
		if i == 1 {
			details.UdpConnectionCount = proto.Uint32(0)
		} else {
			details.TcpConnectionCount = proto.Uint32(uint32(i * 2))
		}
		metric := inventory.Metric{CPUUsage: []float64{80, 20, 80}[i], Details: details,
			ReportUnix: at.Unix(), UptimeSecs: 100 + int64(3*i)}
		if err := inv.AcceptMetric(agent, 1, metric, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := inv.FlushMetrics(ctx, boundary); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		points, err := inv.History(ctx, 1, start, end)
		if err != nil || len(points) != 1 {
			t.Fatalf("history: %+v, %v", points, err)
		}
		p := points[0]
		if p.Samples["cpu"] != 3 || p.Values["cpu"] != 60 || p.Minimum["cpu"] != 20 || p.Maximum["cpu"] != 80 ||
			p.Samples["tcp_connections"] != 2 || p.Values["tcp_connections"] != 2 || p.Minimum["tcp_connections"] != 0 ||
			p.Samples["udp_connections"] != 1 || p.Values["udp_connections"] != 0 || p.Samples["connections"] != 0 ||
			p.NetworkBytes == nil || p.NetworkBytes.Sent != "350" || p.NetworkBytes.Received != "18446744073709551615" || p.NetworkBytes.Complete {
			t.Fatalf("incorrect merged history: %+v, bytes %+v", p, p.NetworkBytes)
		}
		event, err := inv.EventHistory(ctx, 1, agent, start, end)
		if err != nil || !reflect.DeepEqual(event, points) {
			t.Fatalf("event differs: %+v, %v", event, err)
		}
		other, err := inv.EventHistory(ctx, 1, "agent-hidden", start, end)
		if err != nil || len(other) != 0 {
			t.Fatalf("event mixed identities: %+v, %v", other, err)
		}
		public, err := inv.PublicHistory(ctx, "fixture-public", start, end)
		if err != nil || len(public) != 1 || len(public[0].Values) != 4 || public[0].Values["cpu"] != 60 ||
			!reflect.DeepEqual(public[0].NetworkBytes, p.NetworkBytes) {
			t.Fatalf("public projection: %+v, %v", public, err)
		}
	}
	check()
	// Reproduce the overlap after COMMIT but before queue acknowledgement.
	// Only the shared ID may be excluded, not its entire chart bucket.
	pending := inv.PendingSamples([]idgen.ID{1}, start, end)
	if len(pending) != 2 {
		t.Fatalf("expected two unflushed samples, got %d", len(pending))
	}
	row, err := json.Marshal(pending[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO agent_metric_samples SELECT * FROM jsonb_populate_record(NULL::agent_metric_samples, $1::jsonb)", row); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err := db.Exec("DELETE FROM agent_metric_samples WHERE id=$1", pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := inv.FlushMetrics(ctx, boundary.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestDashboardPendingSuffixAndRevocation(t *testing.T) {
	db, inv := pendingHistoryFixture(t)
	ctx := t.Context()
	const agent = "agent-private"
	end := time.Now().UTC().Truncate(5 * time.Minute).Add(5 * time.Minute)
	at := end.Add(-5 * time.Minute)
	read := func(want string) {
		t.Helper()
		traffic, err := inv.DashboardTraffic(ctx, []idgen.ID{1}, end)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			if len(traffic.Ranking) != 0 || len(traffic.Points) != 0 {
				t.Fatalf("unexpected traffic: %+v", traffic)
			}
			return
		}
		if len(traffic.Ranking) != 1 || traffic.Ranking[0].Sent != want || len(traffic.Points) != 1 ||
			traffic.Points[0].NetworkBytes == nil || traffic.Points[0].NetworkBytes.Sent != want ||
			traffic.Points[0].Values["net_uplink_send"] != 4 {
			t.Fatalf("want %s bytes, got %+v", want, traffic)
		}
	}
	add := func(i int, sent uint64) {
		t.Helper()
		sampled := at.Add(time.Duration(i) * 3 * time.Second)
		err := inv.AcceptMetric(agent, 1, inventory.Metric{Details: uplinkDetails(true, uplink("wan", sent, 0)),
			ReportUnix: sampled.Unix(), UptimeSecs: 100 + int64(i*3)}, sampled)
		if err != nil {
			t.Fatal(err)
		}
	}
	read("")
	add(0, 0)
	add(1, 100)
	read("100")
	read("100")
	if err := inv.FlushMetrics(ctx, end); err != nil {
		t.Fatal(err)
	}
	read("100")
	// A late batch becomes visible at the same requested end.
	add(21, 350)
	read("350")
	if _, err := db.Exec("UPDATE agents SET revoked_at=now() WHERE id=$1", agent); err != nil {
		t.Fatal(err)
	}
	read("100")
}
