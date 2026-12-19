package aitools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func TestHistorySummaryPreservesSampleWeightsAndMissingData(t *testing.T) {
	points := []inventory.HistoryPoint{
		{Values: map[string]float64{"cpu": 10}, Minimum: map[string]float64{"cpu": 5}, Maximum: map[string]float64{"cpu": 20}, Samples: map[string]int{"cpu": 2}},
		{Values: map[string]float64{"cpu": 40}, Minimum: map[string]float64{"cpu": 30}, Maximum: map[string]float64{"cpu": 50}, Samples: map[string]int{"cpu": 1}},
	}
	raw, _ := json.Marshal(summarizeHistory(1, time.Now(), time.Now(), points))
	var result struct {
		Values map[string]historyValue `json:"values"`
	}
	if json.Unmarshal(raw, &result) != nil {
		t.Fatal("invalid summary")
	}
	cpu := result.Values["cpu"]
	if cpu.Mean != 20 || cpu.Samples != 3 || cpu.Minimum != 5 || cpu.Maximum != 50 {
		t.Fatal("weights or extrema lost")
	}
	if _, exists := result.Values["memory"]; exists {
		t.Fatal("missing metric invented")
	}
}

func TestLatestMetricsOnlySelectOperationalFacts(t *testing.T) {
	metric := &inventory.MetricView{Details: json.RawMessage(`{"system":{"hostname":"private-host"},"load":{"load1":1.5},"connection_count":6,"networks":[{"name":"secret-interface","addresses":["192.0.2.10"],"send_rate":12,"recv_rate":15,"loopback":false},{"send_rate":100,"recv_rate":100,"loopback":true}]}`)}
	raw, _ := json.Marshal(latestMetrics(metric))
	text := string(raw)
	if !strings.Contains(text, `"network_send_bps":12`) || !strings.Contains(text, `"load1":1.5`) {
		t.Fatal("operational metrics lost")
	}
	if strings.Contains(text, "private-host") || strings.Contains(text, "secret-interface") || strings.Contains(text, "192.0.2.10") {
		t.Fatal("unselected inventory text reached tool output")
	}
}

func TestLatestMetricsKeepsTransportCountsSeparate(t *testing.T) {
	for _, input := range []string{
		`{"connection_count":7}`,
		`{"tcp_connection_count":0,"udp_connection_count":3}`,
		`{"udp_connection_count":0}`,
		`{}`,
	} {
		got := latestMetrics(&inventory.MetricView{Details: json.RawMessage(input)})
		var want map[string]json.RawMessage
		if err := json.Unmarshal([]byte(input), &want); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"connection_count", "tcp_connection_count", "udp_connection_count"} {
			value, exists := got[key]
			raw, present := want[key]
			if exists != present || present && string(value.(json.RawMessage)) != string(raw) {
				t.Fatalf("%s from %s: got %v", key, input, value)
			}
		}
	}
}
