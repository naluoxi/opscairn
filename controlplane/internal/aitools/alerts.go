package aitools

import (
	"context"
	"encoding/json"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func AlertDefinitions() []Definition {
	return []Definition{{
		Name:        "alert_get_context",
		Description: "Read one alert event authorized by the current host ACL and its fixed historical window: five minutes before its hold interval through occurrence (metric end is occurrence plus one PostgreSQL microsecond). Return immutable event facts, current incident state (not historical state), UTC RFC3339 timestamps, [start,end) Agent metric aggregates for the event's Agent only, and bounded SMART history where applicable. Missing or expired history is not zero or proof of health. SMART uses control-plane received_at from start through occurrence inclusive; actual device observation times and continuity remain separate. Use only the event_id explicitly selected by the user. Optional smart_cursor continues the returned SMART page in the same fixed event window; do not infer root cause from correlation. This tool never queries live machines, changes rules, or repairs anything.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"event_id":{"type":"string"},"smart_cursor":{"type":"string","maxLength":256}},"required":["event_id"],"additionalProperties":false}`),
	}}
}

func (r *Registry) alertContext(ctx context.Context, actor *auth.User, call Call) (any, []Ref, error) {
	var args struct {
		EventID string `json:"event_id"`
		Cursor  string `json:"smart_cursor"`
	}
	if Decode(call.Arguments, &args) != nil || len(args.Cursor) > 256 || r.alerts == nil {
		return nil, nil, ErrInvalid
	}
	id, err := resourceID(args.EventID)
	if err != nil {
		return nil, nil, err
	}
	event, err := r.alerts.Event(ctx, actor, id)
	if err != nil {
		return nil, nil, err
	}
	if r.scope != nil && !r.scope.AllowsHost(event.HostID) {
		return nil, nil, ErrContextRevoked
	}
	event.OccurredAt = event.OccurredAt.UTC()
	if event.SampledAt != nil {
		at := event.SampledAt.UTC()
		event.SampledAt = &at
	}
	if args.Cursor != "" && event.DeviceID == "" {
		return nil, nil, ErrInvalid
	}
	now := time.Now().UTC()
	start := event.OccurredAt.UTC().Add(-5*time.Minute - time.Duration(event.HoldSeconds)*time.Second)
	end := event.OccurredAt.UTC().Add(time.Microsecond)
	data := map[string]any{
		"event": event, "observed_at": now, "timezone": "UTC",
		"window":                 map[string]any{"start": start, "end": end, "metric_bounds": "[start,end)", "smart_end": event.OccurredAt.UTC(), "smart_bounds": "[start,smart_end]"},
		"incident_state_meaning": "current_at_read_time_not_at_event",
		"history":                nil, "smart_history": nil,
		"history_status": "outside_retention",
		"metric_units": map[string]string{
			"cpu": "%", "memory": "%", "disk": "%", "swap": "%",
			"load1": "load", "load5": "load", "load15": "load",
			"connections": "count", "tcp_connections": "count", "udp_connections": "count",
			"processes": "count", "net_recv": "B/s", "net_send": "B/s",
			"net_uplink_recv": "B/s", "net_uplink_send": "B/s",
		},
		"network_metric_meanings": map[string]string{
			"connections":                     "Legacy count, may include non-TCP/UDP sockets.",
			"net_recv/net_send":               "Legacy non-loopback interface totals; may include internal traffic and duplicates.",
			"net_uplink_recv/net_uplink_send": "Confirmed host uplinks only.",
		},
		"evidence_limits": "Historical aggregates describe observed samples, not a proven cause. Missing intervals are not zero. Rollups crossing window boundaries are excluded. No live commands or repairs were executed.",
	}
	switch event.Kind {
	case "cpu", "memory", "root_disk":
		data["rule_semantics"] = map[string]string{"value_unit": "%", "firing": ">= threshold", "recovery": "<= recovery_threshold"}
	}
	refs := []Ref{{"host", event.HostID}}
	oldest := now.Add(-inventory.MaxHistory)
	if !end.After(oldest) || !end.After(start) {
		return data, refs, nil
	}
	queryStart := start
	if queryStart.Before(oldest) {
		// Keep the requested window and the actual retained query distinct.
		queryStart = oldest
	}
	data["retained_start"] = queryStart
	points, err := r.inventory.EventHistory(ctx, event.HostID, event.AgentID, queryStart, end)
	if err != nil {
		return nil, nil, err
	}
	data["history"] = summarizeHistory(event.HostID, queryStart, end, points)
	data["history_status"] = "available"
	if len(points) == 0 {
		data["history_status"] = "no_samples"
	}
	if event.DeviceID != "" {
		page, err := r.inventory.SmartHistory(ctx, actor, event.HostID, event.DeviceID, queryStart, event.OccurredAt.UTC(), args.Cursor, 10)
		if err != nil {
			return nil, nil, err
		}
		items := []any{}
		for _, point := range page.Items {
			// Device IDs may survive an Agent replacement; never combine those
			// identities into evidence for the original event.
			if point.AgentID != event.AgentID {
				continue
			}
			family := point.Family
			switch family {
			case "full", "temperature", "gap", "temperature_gap":
			default:
				family = "unknown"
			}
			items = append(items, map[string]any{
				"id": point.ID, "received_at": point.ReceivedAt.UTC(), "observed_at": point.At.UTC(),
				"expires_at": point.ExpiresAt.UTC(), "family": family, "continuity": point.Continuity,
				"sampling_version": point.SamplingVersion, "policy_revision": point.PolicyRevision,
				"health": smartLabel(point.Health), "metrics": smartMetrics(point.Metrics),
				"self_test_outcome": smartLabel(point.SelfTest.Outcome),
				"self_test_status":  smartLabel(point.SelfTest.Status),
			})
		}
		data["smart_history"] = map[string]any{"items": items, "next_cursor": page.Next}
	}
	return data, refs, nil
}
