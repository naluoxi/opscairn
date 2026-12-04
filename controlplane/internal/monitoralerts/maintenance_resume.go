package monitoralerts

import (
	"context"
	"database/sql"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Re-notification is a current observation of an existing incident, never a
// fabricated recovery or a new incident. A stale resource sample leaves the
// durable work pending until fresh evidence arrives or the incident really ends.
func (s *Service) resumeMaintenance(ctx context.Context, tx *sql.Tx, states map[stateKey]*evaluationState, samples map[idgen.ID]observation, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT host_id,version,COALESCE(ended_at,ends_at) FROM monitor_alert_maintenance
WHERE resume_pending AND COALESCE(ended_at,ends_at)<=$1`, now)
	if err != nil {
		return err
	}
	type endedWindow struct {
		host    idgen.ID
		version idgen.Long
		end     time.Time
	}
	var windows []endedWindow
	for rows.Next() {
		var w endedWindow
		if err := rows.Scan(&w.host, &w.version, &w.end); err != nil {
			rows.Close()
			return err
		}
		windows = append(windows, w)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, window := range windows {
		waiting := false
		for _, state := range states {
			if state.HostID != window.host || state.IncidentID == nil {
				continue
			}
			var event Event
			var opened time.Time
			err := tx.QueryRowContext(ctx, `SELECT host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,opened_at,device_id
FROM monitor_alert_incidents WHERE id=$1 AND state='active'`, *state.IncidentID).
				Scan(&event.HostID, &event.HostName, &event.AgentID, &event.Kind, &event.RuleVersion,
					&event.Threshold, &event.RecoveryThreshold, &event.HoldSeconds, &opened, &event.DeviceID)
			if err != nil {
				return err
			}
			if opened.After(window.end) {
				continue
			}
			var already bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM monitor_alert_events WHERE incident_id=$1 AND maintenance_version=$2)`, *state.IncidentID, window.version).Scan(&already); err != nil {
				return err
			}
			if already {
				continue
			}
			sample := samples[state.HostID]
			baseline := sample.CreatedAt
			if sample.SampledAt != nil {
				baseline = *sample.SampledAt
			}
			if state.Kind == AgentDataTimeout && (sample.AgentID != state.AgentID || baseline.After(now)) {
				waiting = true
				continue
			}
			fresh := state.LastValue != nil && (state.Kind == AgentDataTimeout || (state.LastSampleAt != nil && !state.LastSampleAt.After(now) && now.Sub(*state.LastSampleAt) <= SampleFreshness))
			if isSmartKind(state.Kind) {
				fresh = state.Smart != nil && state.Smart.Evidence && !state.Smart.Broken && state.Smart.Exact != nil && state.Smart.FreshUntil != nil && state.Smart.FreshUntil.After(now)
				if fresh {
					event.ExactValue = state.Smart.Exact
					event.Unit = state.Smart.Unit
				}
			}
			if !fresh {
				waiting = true
				continue
			}
			event.ID = s.ids.NewID()
			event.IncidentID = *state.IncidentID
			event.Phase, event.Reason, event.IncidentState = "firing", "maintenance_ended", "active"
			event.Value, event.SampledAt, event.OccurredAt = state.LastValue, state.LastSampleAt, now
			event.MaintenanceVersion = window.version
			if err := s.saveEvent(ctx, tx, event); err != nil {
				return err
			}
		}
		if !waiting {
			if _, err := tx.ExecContext(ctx, `UPDATE monitor_alert_maintenance SET resume_pending=false WHERE host_id=$1 AND version=$2`, window.host, window.version); err != nil {
				return err
			}
		}
	}
	return nil
}
