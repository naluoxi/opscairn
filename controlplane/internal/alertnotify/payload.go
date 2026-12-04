package alertnotify

import (
	"encoding/json"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

type webhookAsset struct {
	ID   idgen.ID `json:"id"`
	Name string   `json:"name"`
}

type webhookAlert struct {
	DeviceID          string     `json:"device_id,omitempty"`
	ExactValue        *string    `json:"exact_value,omitempty"`
	Kind              string     `json:"kind"`
	Phase             string     `json:"phase"`
	Reason            string     `json:"reason"`
	Value             *float64   `json:"value"`
	Unit              string     `json:"unit"`
	Threshold         float64    `json:"threshold"`
	RecoveryThreshold float64    `json:"recovery_threshold"`
	HoldSeconds       int        `json:"hold_seconds"`
	SampledAt         *time.Time `json:"sampled_at"`
	RuleVersion       idgen.Long `json:"rule_version"`
}

type webhookEvent struct {
	SchemaVersion int           `json:"schema_version"`
	EventID       idgen.ID      `json:"event_id"`
	IncidentID    idgen.ID      `json:"incident_id"`
	EventType     string        `json:"event_type"`
	OccurredAt    time.Time     `json:"occurred_at"`
	Asset         *webhookAsset `json:"asset"`
	Alert         *webhookAlert `json:"alert"`
}

func marshalEvent(event monitoralerts.Event) ([]byte, error) {
	if event.ID <= 0 || event.IncidentID <= 0 || event.HostID <= 0 || event.OccurredAt.IsZero() || (event.Phase != "firing" && event.Phase != "recovered") {
		return nil, ErrInvalid
	}
	unit := "percent"
	switch event.Kind {
	case monitoralerts.CPU, monitoralerts.Memory, monitoralerts.RootDisk:
	case monitoralerts.AgentDataTimeout:
		unit = "seconds"
	case monitoralerts.SmartHealth, monitoralerts.SmartSelfTest, monitoralerts.SmartMediaErrors, monitoralerts.SmartReallocated, monitoralerts.SmartPending, monitoralerts.SmartUncorrectable, monitoralerts.SmartCRC:
		unit = "count"
	case monitoralerts.SmartTemperature:
		unit = "celsius"
	case monitoralerts.SmartLife, monitoralerts.SmartSpare:
		unit = "percent"
	default:
		return nil, ErrInvalid
	}
	payload := webhookEvent{
		SchemaVersion: 1,
		EventID:       event.ID,
		IncidentID:    event.IncidentID,
		EventType:     "monitoring.alert." + event.Phase,
		OccurredAt:    event.OccurredAt.UTC(),
		Asset:         &webhookAsset{ID: event.HostID, Name: event.HostName},
		Alert: &webhookAlert{
			DeviceID: event.DeviceID, ExactValue: event.ExactValue, Kind: event.Kind,
			Phase:             event.Phase,
			Reason:            event.Reason,
			Value:             event.Value,
			Unit:              unit,
			Threshold:         event.Threshold,
			RecoveryThreshold: event.RecoveryThreshold,
			HoldSeconds:       event.HoldSeconds,
			SampledAt:         event.SampledAt,
			RuleVersion:       event.RuleVersion,
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, ErrInvalid
	}
	return encoded, nil
}

func marshalTestEvent(id idgen.ID, now time.Time) ([]byte, error) {
	if id <= 0 || now.IsZero() {
		return nil, ErrInvalid
	}
	return json.Marshal(webhookEvent{
		SchemaVersion: 1,
		EventID:       id,
		EventType:     "monitoring.webhook.test",
		OccurredAt:    now.UTC(),
	})
}
