package api

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/proto"
)

func TestNetworkHistorySeparatesConfirmedAndLegacyTraffic(t *testing.T) {
	f, _, host, _ := newRDPFixture(t)
	operator, password, err := f.auth.CreateUserWithRole(t.Context(), "uplink-fixture-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, operator.Username, password, 200)
	const agent = "uplink-fixture"
	if _, err := f.db.Exec("INSERT INTO agents(id,host_id,credential_hash) VALUES($1,$2,'unused')", agent, host); err != nil {
		t.Fatal(err)
	}
	store := inventory.NewStore(f.db, f.ids)
	save := func(details *agentv1.HostDetails) {
		t.Helper()
		if err := store.SaveMetrics(t.Context(), agent, inventory.Metric{Details: details}); err != nil {
			t.Fatal(err)
		}
	}
	// This Panel cannot infer host-boundary totals from older Agent rows.
	legacyRows := []*agentv1.NetworkStats{{Name: "legacy", RecvRate: proto.Float64(80_000_000), SendRate: proto.Float64(90_000_000)}}
	if _, err := f.db.Exec(`INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,net_recv,net_send)
VALUES ($1,$2,now()-interval '10 minutes',0,0,0,123,234)`, f.ids.NewID(), agent); err != nil {
		t.Fatal(err)
	}
	save(&agentv1.HostDetails{Networks: legacyRows})
	const internalRate = 456_000_000.0
	rows := make([]*agentv1.NetworkStats, 128)
	for index := range rows {
		rows[index] = &agentv1.NetworkStats{Name: fmt.Sprint("fixture-", index), RecvRate: proto.Float64(internalRate), SendRate: proto.Float64(internalRate), Role: agentv1.NetworkRole_NETWORK_ROLE_INTERNAL}
	}
	const recv, sent = 2_000_000.0, 1_000_000.0
	save(&agentv1.HostDetails{Networks: rows, NetworkUplinks: &agentv1.NetworkUplinkStats{
		BytesRecv: 48_000_000, BytesSent: 24_000_000, RecvRate: proto.Float64(recv), SendRate: proto.Float64(sent),
	}})
	_, hosts := f.request(t, "GET", "/api/hosts", nil, cookie, "", 200)
	var listed []struct {
		LatestMetric *struct {
			Details struct {
				Networks       []json.RawMessage `json:"networks"`
				NetworkUplinks struct {
					RecvRate float64 `json:"recv_rate"`
					SendRate float64 `json:"send_rate"`
				} `json:"network_uplinks"`
			} `json:"details"`
		} `json:"latest_metric"`
	}
	if err := json.Unmarshal(hosts, &listed); err != nil || len(listed) != 1 || listed[0].LatestMetric == nil {
		t.Fatalf("cannot read latest host details: %v", err)
	}
	latest := listed[0].LatestMetric.Details
	if len(latest.Networks) != 128 || latest.NetworkUplinks.RecvRate != recv || latest.NetworkUplinks.SendRate != sent {
		t.Fatal("latest totals depended on the capped diagnostics rows")
	}
	end := time.Now().Add(time.Second)
	path := fmt.Sprintf("/api/hosts/%d/metrics?%s", host, url.Values{
		"start": {end.Add(-time.Hour).Format(time.RFC3339Nano)}, "end": {end.Format(time.RFC3339Nano)},
	}.Encode())
	_, history := f.request(t, "GET", path, nil, cookie, "", 200)
	var response struct {
		Points []inventory.HistoryPoint `json:"points"`
	}
	if err := json.Unmarshal(history, &response); err != nil {
		t.Fatal(err)
	}
	var foundLegacy, foundNew bool
	for _, point := range response.Points {
		if value, ok := point.Values["net_recv"]; ok {
			if value != 123 || point.Samples["net_recv"] != 1 {
				t.Fatal("new diagnostics contaminated legacy history")
			}
			foundLegacy = true
		}
		if value, ok := point.Values["net_uplink_recv"]; ok {
			if value != recv || point.Maximum["net_uplink_recv"] != recv || point.Values["net_uplink_send"] != sent || point.Samples["net_uplink_recv"] != 1 {
				t.Fatal("internal or legacy traffic entered the uplink history")
			}
			foundNew = true
		}
	}
	if !foundLegacy || !foundNew {
		t.Fatal("expected separately identified legacy and uplink history")
	}

	reported := time.Now().Unix() - 3
	for index, counter := range []uint64{0, math.MaxUint64} {
		details := uplinkDetails(false, uplink("wan0", 0, counter))
		err := store.SaveMetrics(t.Context(), agent, inventory.Metric{
			Details: details, ReportUnix: reported + int64(index)*3, UptimeSecs: 900 + int64(index)*3,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	end = time.Now().Add(time.Second)
	path = fmt.Sprintf("/api/hosts/%d/metrics?%s", host, url.Values{
		"start": {end.Add(-time.Hour).Format(time.RFC3339Nano)}, "end": {end.Format(time.RFC3339Nano)},
	}.Encode())
	_, history = f.request(t, "GET", path, nil, cookie, "", 200)
	if err := json.Unmarshal(history, &response); err != nil {
		t.Fatal(err)
	}
	for _, point := range response.Points {
		if point.NetworkBytes != nil {
			if point.NetworkBytes.Sent != "0" || point.NetworkBytes.Received != "18446744073709551615" {
				t.Fatalf("private route changed the recorded byte counts: %+v", point.NetworkBytes)
			}
			return
		}
	}
	t.Fatal("private route omitted the recorded byte counts")
}

func uplink(name string, sent, received uint64) *agentv1.NetworkStats {
	return &agentv1.NetworkStats{Name: name, Role: agentv1.NetworkRole_NETWORK_ROLE_UPLINK, BytesSent: sent, BytesRecv: received}
}

func uplinkDetails(withRates bool, links ...*agentv1.NetworkStats) *agentv1.HostDetails {
	totals := &agentv1.NetworkUplinkStats{}
	for _, link := range links {
		totals.BytesSent += link.BytesSent
		totals.BytesRecv += link.BytesRecv
	}
	if withRates {
		totals.SendRate, totals.RecvRate = proto.Float64(4), proto.Float64(5)
	}
	return &agentv1.HostDetails{Networks: links, NetworkUplinks: totals}
}

func TestCumulativeNetworkTrafficAcrossRetentionTiers(t *testing.T) {
	db, inv, engine := publishedFixture(t)
	ctx := t.Context()
	const agent = "agent-private"
	now := time.Now()
	base := now.UTC().Add(-2 * time.Hour).Truncate(5 * time.Minute)
	movedSample := func(at time.Time) {
		t.Helper()
		// Place the accepted report and its new baseline at a deterministic
		// Panel time. Preserve an older baseline if this report was incomplete.
		_, err := db.Exec(`WITH selected AS (
	SELECT sampled_at FROM agent_metric_latest WHERE agent_id=$2
), moved AS (
	UPDATE agent_metric_samples m SET sampled_at=$1 FROM selected s
WHERE m.agent_id=$2 AND m.sampled_at=s.sampled_at
)
UPDATE agent_metric_latest
SET network_counter_baseline=jsonb_set(
	CASE WHEN (network_counter_baseline->>'At')::timestamptz=sampled_at
		THEN jsonb_set(network_counter_baseline,'{At}',to_jsonb($1::timestamptz))
		ELSE network_counter_baseline END,
	'{Last,At}',to_jsonb($1::timestamptz)),
	sampled_at=$1
WHERE agent_id=$2`, at, agent)
		if err != nil {
			t.Fatal(err)
		}
	}
	save := func(offset int, uptime int64, details *agentv1.HostDetails, wantSent, wantReceived string) {
		t.Helper()
		at := base.Add(time.Duration(offset) * time.Second)
		if err := inv.SaveMetrics(ctx, agent, inventory.Metric{Details: details, ReportUnix: at.Unix(), UptimeSecs: uptime}); err != nil {
			t.Fatal(err)
		}
		movedSample(at)
		var sent, received string
		err := db.QueryRow(`SELECT coalesce(net_sent_bytes::text,''),coalesce(net_received_bytes::text,'')
FROM agent_metric_samples WHERE agent_id=$1 AND sampled_at=$2`, agent, at).Scan(&sent, &received)
		if err != nil || sent != wantSent || received != wantReceived {
			t.Fatalf("sample %d: got (%q, %q, %v), want (%q, %q)", offset, sent, received, err, wantSent, wantReceived)
		}
	}
	save(10, 610, uplinkDetails(true, uplink("a", 100, 200), uplink("b", 400, 500)), "", "")
	save(70, 670, nil, "", "") // Incomplete restart report keeps the old baseline.
	save(130, 730, uplinkDetails(false, uplink("a", 130, 250), uplink("b", 430, 560)), "60", "110")
	save(133, 733, uplinkDetails(true, uplink("a", 130, 250), uplink("b", 430, 560)), "0", "0")
	save(136, 736, uplinkDetails(true, uplink("a", 131, 251), uplink("c", 900, 900)), "", "")
	// Growth on c masks the smaller counters on a in the aggregate.
	save(139, 739, uplinkDetails(true, uplink("a", 5, 10), uplink("c", 1200, 1200)), "", "")
	save(142, 2, uplinkDetails(false, uplink("a", 8, 12), uplink("c", 1300, 1300)), "", "")
	save(145, 5, uplinkDetails(true, uplink("a", 10, 15), uplink("c", 1304, 1307)), "6", "10")
	save(148, 8, &agentv1.HostDetails{Networks: []*agentv1.NetworkStats{uplink("d", 1, 1)}}, "", "")
	save(151, 11, uplinkDetails(true, uplink("a", 20, 35), uplink("c", 1400, 1400)), "", "")
	save(154, 14, uplinkDetails(true, uplink("a", 21, 36), uplink("c", 1402, 1403)), "3", "4")
	save(310, 170, uplinkDetails(true, uplink("a", 21, 36), uplink("c", 1402, 1403)), "0", "0")
	var rawCount int
	if err := db.QueryRow(`SELECT count(*) FROM agent_metric_samples WHERE agent_id=$1`, agent).Scan(&rawCount); err != nil || rawCount != 12 {
		t.Fatalf("replay changed the row count to %d: %v", rawCount, err)
	}

	checkHistory := func(label string, start, end time.Time, sent, recv string, incomplete bool) {
		t.Helper()
		all, err := inv.History(ctx, 1, start, end)
		if err != nil {
			t.Fatal(err)
		}
		var sawIncomplete bool
		var totalSent, totalReceived big.Int
		for _, sample := range all {
			if sample.NetworkBytes == nil {
				continue
			}
			traffic := sample.NetworkBytes
			tx, _ := new(big.Int).SetString(traffic.Sent, 10)
			rx, _ := new(big.Int).SetString(traffic.Received, 10)
			totalSent.Add(&totalSent, tx)
			totalReceived.Add(&totalReceived, rx)
			sawIncomplete = sawIncomplete || !traffic.Complete
			if traffic.IntervalStart.Before(start) {
				t.Fatalf("%s charged an interval starting before the window", label)
			}
		}
		if totalSent.String() != sent || totalReceived.String() != recv || sawIncomplete != incomplete {
			t.Fatalf("%s: sent %s received %s incomplete %t", label, &totalSent, &totalReceived, sawIncomplete)
		}
	}
	begin, end := base, base.Add(10*time.Minute)
	checkHistory("raw", begin, end, "69", "124", true)
	checkHistory("raw cropped at start of recovery bucket", base.Add(2*time.Minute), end, "9", "14", true)
	retain := func(when time.Time) {
		t.Helper()
		for i := 0; i < 2; i++ {
			if err := inv.RetainHistory(ctx, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	retain(now.Add(48 * time.Hour))
	checkHistory("one minute", begin, end, "69", "124", true)
	checkHistory("cropped archive excludes sums spanning the start", base.Add(2*time.Minute), base.Add(4*time.Minute), "0", "0", false)
	retain(now.Add(8 * 24 * time.Hour))
	checkHistory("five minutes", begin, end, "69", "124", true)
	checkHistory("partial archive end excludes its sums", begin, base.Add(3*time.Minute), "0", "0", false)
	public := serveGet(engine, "/api/public/monitor/nodes/fixture-public/history?hours=6")
	if public.Code != 200 || !strings.Contains(public.Body.String(), `"sent":"69"`) {
		t.Fatalf("public route omitted exact recorded bytes: %d %s", public.Code, public.Body)
	}
	retain(now.Add(32 * 24 * time.Hour))
	checkHistory("expired", begin, end, "0", "0", false)
}

func TestMetricIngestionAfterAgentClockRollback(t *testing.T) {
	db, inv, _ := publishedFixture(t)
	const agent = "agent-private"
	wall := time.Now().Unix()
	var previous time.Time
	save := func(label string, unix, uptime int64, counter uint64, cpu float64, wantSent string) {
		t.Helper()
		details := uplinkDetails(true, uplink("a", counter, 2*counter))
		details.NetworkUplinks.SendRate = proto.Float64(cpu + 4)
		if err := inv.SaveMetrics(t.Context(), agent, inventory.Metric{
			ReportUnix: unix, UptimeSecs: uptime, CPUUsage: cpu, MemoryUsage: cpu + 1, DiskUsage: cpu + 2, Details: details,
		}); err != nil {
			t.Fatal(err)
		}
		var at time.Time
		var latestCPU, memory, disk, rate float64
		var sent string
		err := db.QueryRow(`SELECT l.sampled_at,l.cpu_usage,m.memory_usage,m.disk_usage,m.net_uplink_send,coalesce(m.net_sent_bytes::text,'')
FROM agent_metric_latest l JOIN agent_metric_samples m USING (agent_id,sampled_at)
WHERE l.agent_id=$1`, agent).Scan(&at, &latestCPU, &memory, &disk, &rate, &sent)
		if err != nil || !at.After(previous) || latestCPU != cpu || memory != cpu+1 || disk != cpu+2 || rate != cpu+4 || sent != wantSent {
			t.Fatalf("%s: got %v CPU %v memory %v disk %v rate %v bytes %q (%v)", label, at, latestCPU, memory, disk, rate, sent, err)
		}
		previous = at
	}
	save("first baseline", wall, 100, 100, 1, "")
	save("normal report", wall+3, 103, 110, 2, "10")
	save("clock corrected backward", wall-600, 106, 115, 3, "")
	save("replay from before correction", wall+3, 103, 110, 4, "")
	save("out of order after correction", wall-601, 105, 111, 5, "")
	save("recovered before old wall time", wall-597, 109, 125, 6, "10")
	save("duplicate with same uptime", wall-597, 109, 125, 7, "")
	save("reboot with lower wall time", wall-800, 2, 3, 8, "")
	save("delayed previous boot", wall-594, 112, 140, 9, "")
	save("new boot accumulates", wall-797, 5, 8, 10, "5")

	// Competing copies both enter ordinary history but contribute bytes once.
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- inv.SaveMetrics(t.Context(), agent, inventory.Metric{
				ReportUnix: wall - 794, UptimeSecs: 8, Details: uplinkDetails(true, uplink("a", 15, 30)),
			})
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	var count int
	var sent, received string
	err := db.QueryRow(`SELECT count(*),sum(net_sent_bytes)::text,sum(net_received_bytes)::text
FROM agent_metric_samples WHERE agent_id=$1`, agent).Scan(&count, &sent, &received)
	if err != nil || count != 12 || sent != "32" || received != "64" {
		t.Fatalf("history: got %d samples, %s sent, %s received (%v)", count, sent, received, err)
	}
}

func TestNetworkBucketClosingEdges(t *testing.T) {
	db, inv, _ := publishedFixture(t)
	end := time.Now().UTC().Truncate(time.Second)
	if end.Second() < 5 {
		end = end.Add(-10 * time.Second)
	}
	start := end.Add(-720 * time.Hour)
	width := 72 * time.Minute
	bin := end.Truncate(width).Add(-width)
	// A five-minute archive can straddle a 72-minute display boundary.
	archive := bin.Add(-12 * 24 * time.Hour).Truncate(width)
	for archive.Truncate(5 * time.Minute).Equal(archive) {
		archive = archive.Add(width)
	}
	from := archive.Truncate(5 * time.Minute)
	if _, err := db.Exec(`
 INSERT INTO agent_metric_rollups(agent_id,bucket_at,resolution,cpu_count,net_uplink_send_sum,net_uplink_send_count,net_uplink_send_max,net_sent_bytes,net_received_bytes,net_observation_count,net_interval_start)
 VALUES ('agent-private',$1,300,2,20,2,17,100,120,2,$1),('agent-private',$2,60,1,1,1,1,30,35,1,$2)`, from, bin.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,net_uplink_send,net_sent_bytes,net_received_bytes,net_interval_start)
 VALUES (901,'agent-private',$1,1,1,1,4,20,25,$1::timestamptz-interval '3 seconds'),
 (902,'agent-private',$2,1,1,1,8,10,15,$2::timestamptz-interval '3 seconds')`, bin.Add(time.Minute), end.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	points, err := inv.History(t.Context(), 1, start, end)
	if err != nil || len(points) != 4 {
		t.Fatalf("history: %+v %v", points, err)
	}
	for i, want := range []time.Time{from.Add(5 * time.Minute), bin.Add(-48*time.Hour + time.Minute), bin.Add(width), end} {
		p := points[i]
		if !p.BucketEnd.Equal(want) || !p.BucketStart.Before(p.BucketEnd) || p.NetworkBytes == nil {
			t.Fatalf("bucket %d: %+v want %v", i, p, want)
		}
		short, err := inv.History(t.Context(), 1, p.BucketStart, p.BucketEnd)
		if err != nil || len(short) != 1 || !reflect.DeepEqual(short[0].NetworkBytes, p.NetworkBytes) {
			t.Fatalf("short window %d: %+v %v", i, short, err)
		}
	}
	if points[0].Maximum["net_uplink_send"] != 17 {
		t.Fatal("archive lost its maximum")
	}
}
