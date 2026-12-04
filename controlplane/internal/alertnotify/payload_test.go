package alertnotify

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

func fixtureEvent() monitoralerts.Event {
	now := time.Date(2026, 10, 28, 1, 2, 3, 123456789, time.UTC)
	value := 92.5
	return monitoralerts.Event{
		ID: 9007199254740993, IncidentID: 9007199254740994, HostID: 9007199254740995,
		HostName: "isolated-host", AgentID: "private-agent-identifier", Kind: monitoralerts.CPU,
		Phase: "firing", Reason: "threshold_exceeded", IncidentState: "active", Value: &value,
		Threshold: 90, RecoveryThreshold: 80, HoldSeconds: 60, RuleVersion: 3,
		SampledAt: &now, OccurredAt: now,
	}
}

func TestEventPayloadSchemaAndProjection(t *testing.T) {
	event := fixtureEvent()
	body, err := marshalEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	expected := `{"schema_version":1,"event_id":"9007199254740993","incident_id":"9007199254740994","event_type":"monitoring.alert.firing","occurred_at":"2026-10-28T01:02:03.123456789Z","asset":{"id":"9007199254740995","name":"isolated-host"},"alert":{"kind":"cpu","phase":"firing","reason":"threshold_exceeded","value":92.5,"unit":"percent","threshold":90,"recovery_threshold":80,"hold_seconds":60,"sampled_at":"2026-10-28T01:02:03.123456789Z","rule_version":"3"}}`
	if string(body) != expected {
		t.Fatalf("payload does not match schema: %s", body)
	}
	if bytes.Contains(body, []byte(event.AgentID)) || bytes.Contains(body, []byte("agent_id")) || bytes.Contains(body, []byte("incident_state")) {
		t.Fatal("internal event fields leaked into the payload")
	}
	for _, kind := range []string{monitoralerts.Memory, monitoralerts.RootDisk, monitoralerts.AgentDataTimeout} {
		event.Kind = kind
		event.Phase, event.Reason = "recovered", "recovered"
		event.Value, event.SampledAt = nil, nil
		body, err := marshalEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		var payload webhookEvent
		if json.Unmarshal(body, &payload) != nil || payload.EventType != "monitoring.alert.recovered" || payload.Alert == nil || payload.Alert.Value != nil || payload.Alert.SampledAt != nil {
			t.Fatal("recovery or missing-sample projection is invalid")
		}
		unit := "percent"
		if kind == monitoralerts.AgentDataTimeout {
			unit = "seconds"
		}
		if payload.Alert.Unit != unit {
			t.Fatal("kind uses the wrong unit")
		}
	}
}

func TestEventPayloadRejectsInvalidFacts(t *testing.T) {
	for _, mutate := range []func(*monitoralerts.Event){
		func(event *monitoralerts.Event) { event.ID = 0 },
		func(event *monitoralerts.Event) { event.IncidentID = 0 },
		func(event *monitoralerts.Event) { event.HostID = 0 },
		func(event *monitoralerts.Event) { event.OccurredAt = time.Time{} },
		func(event *monitoralerts.Event) { event.Phase = "closed" },
		func(event *monitoralerts.Event) { event.Phase = "pending" },
		func(event *monitoralerts.Event) { event.Kind = "unknown" },
		func(event *monitoralerts.Event) { event.Threshold = math.Inf(1) },
		func(event *monitoralerts.Event) {
			value := math.NaN()
			event.Value = &value
		},
	} {
		event := fixtureEvent()
		mutate(&event)
		if _, err := marshalEvent(event); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid event facts were encoded")
		}
	}
}

func TestSyntheticTestPayload(t *testing.T) {
	now := time.Date(2026, 10, 28, 1, 2, 3, 0, time.UTC)
	body, err := marshalTestEvent(101, now)
	if err != nil {
		t.Fatal(err)
	}
	expected := `{"schema_version":1,"event_id":"101","incident_id":"0","event_type":"monitoring.webhook.test","occurred_at":"2026-10-28T01:02:03Z","asset":null,"alert":null}`
	if string(body) != expected {
		t.Fatalf("synthetic test schema changed: %s", body)
	}
	if _, err := marshalTestEvent(0, now); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid test event ID accepted")
	}
	if _, err := marshalTestEvent(101, time.Time{}); !errors.Is(err, ErrInvalid) {
		t.Fatal("missing test occurrence time accepted")
	}
}

func TestSmartWebhookPreservesExactValueAndAnonymousDevice(t *testing.T) {
	event := fixtureEvent()
	event.Kind = monitoralerts.SmartMediaErrors
	event.Value = nil
	exact := "18446744073709551616"
	event.ExactValue = &exact
	event.DeviceID = strings.Repeat("a", 64)
	raw, err := marshalEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Schema int `json:"schema_version"`
		Alert  struct {
			Value  *float64 `json:"value"`
			Exact  string   `json:"exact_value"`
			Device string   `json:"device_id"`
			Unit   string   `json:"unit"`
		} `json:"alert"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Schema != 1 || payload.Alert.Value != nil || payload.Alert.Exact != exact || payload.Alert.Device != event.DeviceID || payload.Alert.Unit != "count" {
		t.Fatalf("lossy SMART payload: %s", raw)
	}
	if bytes.Contains(raw, []byte(event.AgentID)) || bytes.Contains(raw, []byte("serial")) || bytes.Contains(raw, []byte("raw")) {
		t.Fatal("private metadata leaked")
	}
}
