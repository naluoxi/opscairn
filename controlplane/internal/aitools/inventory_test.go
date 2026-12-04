package aitools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func TestSmartFactsKeepExactFullValuesAndTemperatureClock(t *testing.T) {
	full, light, temperature := "9007199254740993", "9007199254740994", "32.5"
	disk := diskhealth.Disk{
		FullMetrics: map[string]diskhealth.Value{"bytes_written": {Value: &full, Status: "ok"}},
		Metrics: map[string]diskhealth.Value{
			"bytes_written": {Value: &light, Status: "ok"},
			"temperature":   {Value: &temperature, Status: "ok"},
		},
	}
	raw, _ := json.Marshal(smartCurrentMetrics(disk))
	if !strings.Contains(string(raw), full) || strings.Contains(string(raw), light) || !strings.Contains(string(raw), temperature) {
		t.Fatal("full facts and independently sampled temperature were mixed", string(raw))
	}
}

func TestSmartProjectionRejectsFreeTextAndFitsBudget(t *testing.T) {
	secret := "password=not-a-number"
	metrics := map[string]diskhealth.Value{
		"temperature": {Value: &secret, Unit: "private-unit", Status: "private-status", Source: "private-source"},
		"private-key": {Value: &secret},
	}
	raw, _ := json.Marshal(smartMetrics(metrics))
	for _, omitted := range []string{secret, "private-unit", "private-status", "private-source", "private-key"} {
		if strings.Contains(string(raw), omitted) {
			t.Fatal("free-form data reached model", omitted)
		}
	}
	large := strings.Repeat("9", 100)
	for _, key := range diskhealth.MetricKeys {
		metrics[key] = diskhealth.Value{Value: &large, Status: "ok"}
	}
	items := []any{}
	for i := 0; i < 10; i++ {
		items = append(items, map[string]any{"metrics": smartMetrics(metrics)})
	}
	raw, _ = json.Marshal(items)
	if len(raw) > MaxResultBytes-4096 {
		t.Fatal("maximum numeric page exceeded result budget", len(raw))
	}
}
