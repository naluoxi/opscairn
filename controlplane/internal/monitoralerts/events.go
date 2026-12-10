package monitoralerts

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

// Event reads one immutable transition under the current user's host ACL.
// An event ID or its saved host name never grants access to that host.
func (s *Service) Event(ctx context.Context, actor *auth.User, id idgen.ID) (Event, error) {
	var event Event
	if actor == nil || actor.ID <= 0 || id <= 0 {
		return event, ErrDenied
	}
	err := s.db.QueryRowContext(ctx, `SELECT e.id,e.incident_id,e.host_id,e.host_name,e.agent_id,e.kind,e.phase,e.reason,
i.state,e.value,e.threshold,e.recovery_threshold,e.hold_seconds,e.rule_version,e.sampled_at,e.occurred_at,
e.notification_suppressed,COALESCE(e.maintenance_version,0),e.device_id,e.exact_value,e.unit
FROM monitor_alert_events e JOIN monitor_alert_incidents i ON i.id=e.incident_id
JOIN hosts h ON h.id=e.host_id JOIN users u ON u.id=$1
WHERE e.id=$2 AND u.enabled AND (u.role='admin' OR EXISTS(
SELECT 1 FROM host_grants g WHERE g.user_id=u.id AND g.host_id=h.id))`, actor.ID, id).Scan(
		&event.ID, &event.IncidentID, &event.HostID, &event.HostName, &event.AgentID,
		&event.Kind, &event.Phase, &event.Reason, &event.IncidentState, &event.Value, &event.Threshold,
		&event.RecoveryThreshold, &event.HoldSeconds, &event.RuleVersion, &event.SampledAt, &event.OccurredAt,
		&event.NotificationSuppressed, &event.MaintenanceVersion, &event.DeviceID, &event.ExactValue, &event.Unit)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, ErrDenied
	}
	return event, err
}

func (s *Service) Events(ctx context.Context, actor *auth.User, query EventQuery) (EventPage, error) {
	if actor == nil || actor.ID <= 0 {
		return EventPage{}, ErrDenied
	}
	if (query.Kind != "" && !validKind(query.Kind)) || (query.DeviceID != "" && !diskhealth.ValidID(query.DeviceID)) || query.HostID < 0 || query.BeforeID < 0 || query.Limit < 0 || query.Limit > 100 ||
		(query.State != "" && query.State != "all" && query.State != "active" && query.State != "closed") {
		return EventPage{}, ErrInvalid
	}
	if query.Limit == 0 {
		query.Limit = 30
	}
	var enabled bool
	if err := s.db.QueryRowContext(ctx, `SELECT enabled FROM users WHERE id=$1`, actor.ID).Scan(&enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return EventPage{}, ErrDenied
		}
		return EventPage{}, err
	}
	if !enabled {
		return EventPage{}, ErrDenied
	}
	// Current host.view ACL is applied before pagination. Event snapshots do not
	// grant access after a host grant or administrator role is revoked.
	rows, err := s.db.QueryContext(ctx, `SELECT e.id,e.incident_id,e.host_id,e.host_name,e.agent_id,e.kind,e.phase,e.reason,
i.state,e.value,e.threshold,e.recovery_threshold,e.hold_seconds,e.rule_version,e.sampled_at,e.occurred_at,e.notification_suppressed,COALESCE(e.maintenance_version,0),e.device_id,e.exact_value,e.unit
FROM monitor_alert_events e JOIN monitor_alert_incidents i ON i.id=e.incident_id
JOIN hosts h ON h.id=e.host_id JOIN users u ON u.id=$1
WHERE u.enabled AND (u.role='admin' OR EXISTS(SELECT 1 FROM host_grants g WHERE g.user_id=u.id AND g.host_id=h.id))
AND ($2::bigint=0 OR e.host_id=$2) AND ($3::bigint=0 OR e.id<$3)
AND ($4 IN ('','all') OR ($4='active' AND i.state='active') OR ($4='closed' AND i.state<>'active'))
AND ($6='' OR e.kind=$6) AND ($7='' OR e.device_id=$7)
ORDER BY e.id DESC LIMIT $5`, actor.ID, query.HostID, query.BeforeID, query.State, query.Limit+1, query.Kind, query.DeviceID)
	if err != nil {
		return EventPage{}, err
	}
	defer rows.Close()
	page := EventPage{Items: []Event{}}
	for rows.Next() {
		var event Event
		if err := rows.Scan(&event.ID, &event.IncidentID, &event.HostID, &event.HostName, &event.AgentID,
			&event.Kind, &event.Phase, &event.Reason, &event.IncidentState, &event.Value, &event.Threshold,
			&event.RecoveryThreshold, &event.HoldSeconds, &event.RuleVersion, &event.SampledAt, &event.OccurredAt, &event.NotificationSuppressed, &event.MaintenanceVersion, &event.DeviceID, &event.ExactValue, &event.Unit); err != nil {
			return EventPage{}, err
		}
		page.Items = append(page.Items, event)
	}
	if err := rows.Err(); err != nil {
		return EventPage{}, err
	}
	if len(page.Items) > query.Limit {
		page.Items = page.Items[:query.Limit]
		id := page.Items[len(page.Items)-1].ID
		page.NextBeforeID = &id
	}
	return page, nil
}

// ActiveHostIDs includes each visible, deployed host at most once, regardless of
// how many incidents are active or how the event list is paginated.
func (s *Service) ActiveHostIDs(ctx context.Context, actor *auth.User) ([]idgen.ID, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, ErrDenied
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT i.host_id
FROM monitor_alert_incidents i
JOIN hosts h ON h.id=i.host_id
JOIN agents a ON a.host_id=h.id
JOIN users u ON u.id=$1
WHERE i.state='active' AND h.removed_at IS NULL AND u.enabled
AND (u.role='admin' OR EXISTS(SELECT 1 FROM host_grants g WHERE g.user_id=u.id AND g.host_id=h.id))
ORDER BY i.host_id`, actor.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hosts := []idgen.ID{}
	for rows.Next() {
		var host idgen.ID
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, rows.Err()
}

func (s *Service) saveEvent(ctx context.Context, tx *sql.Tx, event Event) error {
	var muted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM monitor_alert_maintenance
WHERE host_id=$1 AND started_at<=$2 AND ends_at>$2 AND (ended_at IS NULL OR ended_at>$2))`, event.HostID, event.OccurredAt).Scan(&muted); err != nil {
		return err
	}
	event.NotificationSuppressed = muted
	_, err := tx.ExecContext(ctx, `INSERT INTO monitor_alert_events
(id,incident_id,host_id,host_name,agent_id,kind,phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,sampled_at,occurred_at,notification_suppressed,maintenance_version,device_id,exact_value,unit)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,NULLIF($17,0),$18,$19,$20)`, event.ID, event.IncidentID,
		event.HostID, event.HostName, event.AgentID, event.Kind, event.Phase, event.Reason, event.Value,
		event.Threshold, event.RecoveryThreshold, event.HoldSeconds, event.RuleVersion, event.SampledAt, event.OccurredAt, event.NotificationSuppressed, event.MaintenanceVersion, event.DeviceID, event.ExactValue, event.Unit)
	if err != nil {
		return err
	}
	if s.sink != nil && !muted {
		return s.sink.EnqueueTx(ctx, tx, event)
	}
	return nil
}

func (s *Service) openIncident(ctx context.Context, tx *sql.Tx, rule Rule, sample observation, change transition, now time.Time) (idgen.ID, error) {
	id := s.ids.NewID()
	_, err := tx.ExecContext(ctx, `INSERT INTO monitor_alert_incidents
(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at,device_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'active',$10,$11)`, id, sample.HostID, sample.HostName,
		sample.AgentID, rule.Kind, rule.Version, rule.Threshold, rule.RecoveryThreshold, rule.HoldSeconds, now, sample.DeviceID)
	if err != nil {
		return 0, err
	}
	event := Event{ID: s.ids.NewID(), IncidentID: id, HostID: sample.HostID, HostName: sample.HostName,
		AgentID: sample.AgentID, Kind: rule.Kind, Phase: change.Phase, Reason: change.Reason, IncidentState: "active",
		DeviceID: sample.DeviceID, ExactValue: change.ExactValue, Unit: change.Unit, Value: change.Value, Threshold: rule.Threshold, RecoveryThreshold: rule.RecoveryThreshold,
		HoldSeconds: rule.HoldSeconds, RuleVersion: rule.Version, SampledAt: change.SampledAt, OccurredAt: now}
	return id, s.saveEvent(ctx, tx, event)
}

func (s *Service) endIncident(ctx context.Context, tx *sql.Tx, id idgen.ID, phase, reason string, value *float64, sampledAt *time.Time, now time.Time, detail ...*transition) error {
	var event Event
	err := tx.QueryRowContext(ctx, `UPDATE monitor_alert_incidents SET state=$2,closed_at=$3,close_reason=$4
WHERE id=$1 AND state='active'
RETURNING host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,device_id`,
		id, phase, now, reason).Scan(&event.HostID, &event.HostName, &event.AgentID, &event.Kind,
		&event.RuleVersion, &event.Threshold, &event.RecoveryThreshold, &event.HoldSeconds, &event.DeviceID)
	if err != nil {
		return err
	}
	event.ID = s.ids.NewID()
	event.IncidentID = id
	event.Phase = phase
	event.Reason = reason
	event.IncidentState = phase
	if len(detail) > 0 && detail[0] != nil {
		event.ExactValue = detail[0].ExactValue
		event.Unit = detail[0].Unit
	}
	event.Value = value
	event.SampledAt = sampledAt
	event.OccurredAt = now
	return s.saveEvent(ctx, tx, event)
}
