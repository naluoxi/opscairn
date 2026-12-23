package aitools

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

var smartNumber = regexp.MustCompile(`^-?[0-9]{1,100}(\.[0-9]{1,6})?$`)

func smartLabel(text string) string {
	switch text {
	case "", "ok", "healthy", "warning", "critical", "unknown", "unsupported", "not_collected", "unavailable", "error", "partial", "sleeping", "standby", "backend_missing", "protocol_unsupported", "power_guard_unsupported", "json_unsupported", "discovery_failed", "device_unavailable", "collection_failed", "power_state_unavailable", "not_run", "passed", "failed", "nvme", "hdd", "ssd", "ATA", "NVMe", "SCSI", "SAT":
		return text
	}
	return "unknown"
}

// Only fixed numeric facts are model-visible. No serials, paths, raw text,
// diagnostic strings, arbitrary metric keys or self-test result prose.
func smartMetrics(metrics map[string]diskhealth.Value) map[string]any {
	out := map[string]any{}
	for _, key := range diskhealth.MetricKeys {
		item, ok := metrics[key]
		if !ok {
			continue
		}
		var number *string
		status := smartLabel(item.Status)
		if item.Value != nil && smartNumber.MatchString(*item.Value) {
			number = item.Value
		} else if item.Value != nil {
			status = "unavailable"
		}
		units := map[string]string{
			"temperature":               "°C",
			"controller_temperature":    "°C",
			"power_on_hours":            "hours",
			"bytes_written":             "bytes",
			"bytes_read":                "bytes",
			"remaining_life":            "%",
			"available_spare":           "%",
			"available_spare_threshold": "%",
			"warning_temp_minutes":      "minutes",
			"critical_temp_minutes":     "minutes",
			"critical_warning":          "bitmask",
		}
		unit := units[key]
		if unit == "" {
			unit = "count"
		}
		out[key] = map[string]any{"value": number, "unit": unit, "status": status}
	}
	return out
}

func smartCurrentMetrics(disk diskhealth.Disk) map[string]any {
	metrics := disk.FullMetrics
	if metrics == nil {
		metrics = disk.Metrics
	}
	out := smartMetrics(metrics)
	if temperature, ok := disk.Metrics["temperature"]; ok {
		out["temperature"] = smartMetrics(map[string]diskhealth.Value{"temperature": temperature})["temperature"]
	}
	return out
}

func (r *Registry) readInventory(ctx context.Context, actor *auth.User, call Call) (any, []Ref, error) {
	var args struct {
		HostID      string `json:"host_id"`
		ContainerID string `json:"container_id"`
		DeviceID    string `json:"device_id"`
		Offset      int    `json:"offset"`
		Limit       int    `json:"limit"`
		Minutes     int    `json:"minutes"`
		Cursor      string `json:"cursor"`
		End         string `json:"end"`
	}
	if Decode(call.Arguments, &args) != nil || args.Offset < 0 || args.Offset > 10000 {
		return nil, nil, ErrInvalid
	}
	id, err := resourceID(args.HostID)
	if err != nil {
		return nil, nil, err
	}
	refs := []Ref{{"host", id}}
	if call.Name == "asset_docker_read" {
		refs = append(refs, Ref{"docker_host", id})
		if args.DeviceID != "" || args.Minutes != 0 || args.Cursor != "" || args.End != "" || (args.ContainerID != "" && (!dockermanagement.ValidID(args.ContainerID) || args.Offset != 0)) {
			return nil, nil, ErrInvalid
		}
	} else if args.ContainerID != "" {
		return nil, nil, ErrInvalid
	}
	if err := r.Check(ctx, actor, refs); err != nil {
		return nil, nil, err
	}
	hosts, err := r.inventory.ListHosts(ctx, r.threshold)
	if err != nil {
		return nil, nil, err
	}
	var host *inventory.HostView
	for i := range hosts {
		if hosts[i].HostID == id {
			host = &hosts[i]
			break
		}
	}
	if host == nil {
		return nil, nil, authz.ErrNotFound
	}
	if call.Name == "asset_docker_read" {
		if r.operations == nil {
			return nil, nil, errors.New("Docker query service unavailable")
		}
		if args.Limit == 0 {
			args.Limit = 25
		}
		if args.Limit < 1 || args.Limit > 50 {
			return nil, nil, ErrInvalid
		}
		var facts operation.DockerFacts
		if r.scope != nil {
			facts, err = r.operations.ReadDockerWithGrant(ctx, actor, r.checkGrant, *host, args.ContainerID)
		} else {
			facts, err = r.operations.ReadDocker(ctx, actor, call.SessionToken, *host, args.ContainerID)
		}
		if err != nil {
			return nil, nil, err
		}
		known := len(facts.Containers)
		start := min(args.Offset, known)
		end := min(start+args.Limit, known)
		var next any
		if end < known {
			next = end
		}
		var count any
		if facts.Code == "ok" {
			count = known
		}
		return map[string]any{
			"host_id":         id,
			"code":            facts.Code,
			"sampled_at":      facts.SampledAt,
			"expires_at":      facts.ExpiresAt,
			"stale":           facts.Stale,
			"containers":      facts.Containers[start:end],
			"known_count":     count,
			"count_truncated": facts.Truncated,
			"truncated":       facts.Truncated || end < known,
			"next_offset":     next,
		}, refs, nil
	}
	if args.Limit == 0 {
		args.Limit = 5
	}
	if args.Limit < 1 || args.Limit > 10 || (args.DeviceID != "" && !diskhealth.ValidID(args.DeviceID)) {
		return nil, nil, ErrInvalid
	}
	if call.Name == "asset_smart_history" {
		if args.DeviceID == "" || args.Offset != 0 || args.Minutes < 1 || args.Minutes > 43200 || len(args.Cursor) > 1024 {
			return nil, nil, ErrInvalid
		}
		end := time.Now().UTC()
		if args.End != "" {
			end, err = time.Parse(time.RFC3339Nano, args.End)
			if err != nil || end.After(time.Now().Add(time.Minute)) || end.Before(time.Now().Add(-720*time.Hour)) {
				return nil, nil, ErrInvalid
			}
		} else if args.Cursor != "" {
			return nil, nil, ErrInvalid
		}
		start := end.Add(-time.Duration(args.Minutes) * time.Minute)
		page, err := r.inventory.SmartHistory(ctx, actor, id, args.DeviceID, start, end, args.Cursor, args.Limit)
		if err != nil {
			return nil, nil, err
		}
		items := []any{}
		for _, point := range page.Items {
			items = append(items, map[string]any{
				"received_at":       point.ReceivedAt,
				"sampled_at":        point.At,
				"expires_at":        point.ExpiresAt,
				"stale":             !host.Online || !host.SmartEnabled || !time.Now().Before(point.ExpiresAt),
				"family":            point.Family,
				"continuity":        point.Continuity,
				"sampling_version":  point.SamplingVersion,
				"health":            smartLabel(point.Health),
				"metrics":           smartMetrics(point.Metrics),
				"self_test_outcome": smartLabel(point.SelfTest.Outcome),
			})
		}
		return map[string]any{
			"host_id":            id,
			"device_id":          args.DeviceID,
			"source":             "stored_history",
			"agent_online":       host.Online,
			"collection_enabled": host.SmartEnabled,
			"start":              start,
			"end":                end,
			"items":              items,
			"next_cursor":        page.Next,
			"truncated":          page.Next != "",
		}, refs, nil
	}
	if args.Minutes != 0 || args.Cursor != "" || args.End != "" || (args.DeviceID != "" && args.Offset != 0) {
		return nil, nil, ErrInvalid
	}
	current, err := r.inventory.Smart(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	items := []any{}
	matched := 0
	more := false
	for _, disk := range current.Snapshot.Disks {
		if args.DeviceID != "" && args.DeviceID != disk.ID {
			continue
		}
		matched++
		if matched <= args.Offset {
			continue
		}
		if len(items) == args.Limit {
			more = true
			break
		}
		stale := disk.Stale || !host.Online
		health := disk.FullHealth
		if health == "" {
			health = disk.Health
		}
		items = append(items, map[string]any{
			"id":                     disk.ID,
			"protocol":               smartLabel(disk.Protocol),
			"media":                  smartLabel(disk.Media),
			"health":                 smartLabel(health),
			"status":                 smartLabel(disk.Status),
			"code":                   smartLabel(disk.Code),
			"sampled_at":             disk.SampledAt,
			"expires_at":             disk.ExpiresAt,
			"stale":                  stale,
			"temperature_at":         disk.TemperatureAt,
			"temperature_expires_at": disk.TemperatureExpiresAt,
			"temperature_stale":      !current.Enabled || !host.Online || disk.TemperatureExpiresAt == nil || !time.Now().Before(*disk.TemperatureExpiresAt),
			"metrics":                smartCurrentMetrics(disk),
			"self_test_outcome":      smartLabel(disk.SelfTest.Outcome),
			"self_test_status":       smartLabel(disk.SelfTest.Status),
		})
	}
	var next any
	if more {
		next = args.Offset + args.Limit
	}
	code := smartLabel(current.Snapshot.Code)
	if args.DeviceID != "" && len(items) == 0 {
		code = "device_not_found"
	}
	return map[string]any{
		"host_id":            id,
		"source":             "cached_only",
		"agent_online":       host.Online,
		"collection_enabled": current.Enabled,
		"received_at":        current.ReceivedAt,
		"status":             smartLabel(current.Snapshot.Status),
		"code":               code,
		"items":              items,
		"truncated":          more || current.Snapshot.Truncated,
		"next_offset":        next,
	}, refs, nil
}
