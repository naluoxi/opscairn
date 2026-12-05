package api

import (
	"encoding/json"
	"fmt"
	"net/url"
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
}
