package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type AuditOperationRecord struct {
	AuditRecord
	StartedAt  time.Time `json:"started_at"`
	EventCount int       `json:"event_count"`
	DurationMS *int64    `json:"duration_ms,omitempty"`
	Status     string    `json:"status,omitempty"`
}

type AuditOperationPage[T any] struct {
	Items    []T    `json:"items"`
	Total    int    `json:"total"`
	Page     int    `json:"page"`
	Snapshot string `json:"snapshot,omitempty"`
}

// Audit events are append-only. Timestamp cutoffs alone let an older,
// in-flight transaction move rows between pages after it commits. Preserve
// its visibility boundary without holding a database connection between GETs.
func (s *Service) auditSnapshot(ctx context.Context, actor *User, filter *AuditFilter, page int, token string) (string, error) {
	if _, err := s.validateAuditQuery(ctx, actor, filter); err != nil {
		return "", err
	}
	if page < 1 || page > 1<<31-1 || filter.Cursor != "" || len(token) > 8192 {
		return "", ErrAuditQuery
	}
	if token == "" {
		var snapshot string
		if err := s.db.QueryRowContext(ctx, "SELECT pg_current_snapshot()::text").Scan(&snapshot); err != nil {
			return "", ErrAuditUnavailable
		}
		return snapshot, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(data) == 0 || strings.Trim(string(data), "0123456789:,") != "" {
		return "", ErrAuditQuery
	}
	return string(data), nil
}

func auditPageError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "22P02" {
		return ErrAuditQuery
	}
	return ErrAuditUnavailable
}

// xmin contains only the low 32 bits of the inserting transaction ID. Recover
// its epoch relative to the current statement's last possible visible XID,
// even if the counter wrapped between pages. Only then compare it with the
// original page's snapshot. Keep the per-operation index usable for details.
const auditRowVisible = `pg_visible_in_snapshot(
   (last_xid - ((last_xid - a.xmin::text::bigint) & 4294967295))::text::xid8,
   $1::text::pg_snapshot)`

const auditVisibility = `WITH xid_bound AS MATERIALIZED (
 SELECT pg_snapshot_xmax(pg_current_snapshot())::text::bigint - 1 AS last_xid
), visible AS NOT MATERIALIZED (
 SELECT a.* FROM audit_logs a CROSS JOIN xid_bound
 WHERE ` + auditRowVisible + `
)`

// Fetch summary facts only for the requested page. Repeated phases (for
// instance thousands of files in a directory copy) are bounded by action and
// outcome here. The timeline retains every event, in chronological order.
func (s *Service) AuditOperations(ctx context.Context, actor *User, filter AuditFilter, page int, token string) (AuditOperationPage[AuditOperationRecord], error) {
	result := AuditOperationPage[AuditOperationRecord]{Items: []AuditOperationRecord{}, Page: page}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snapshot, err := s.auditSnapshot(ctx, actor, &filter, page, token)
	if err != nil {
		return result, err
	}
	result.Snapshot = base64.RawURLEncoding.EncodeToString([]byte(snapshot))
	conditions, args := auditConditions(filter, []any{snapshot, filter.Limit, int64(page-1) * int64(filter.Limit)}, true)
	having := ""
	if len(conditions) > 0 {
		having = " HAVING " + strings.Join(conditions, " AND ")
	}
	query := auditVisibility + `, groups AS MATERIALIZED (
 SELECT operation_key, min(created_at) AS started, max(created_at) AS latest, max(id) AS anchor, count(*) AS events
 FROM visible
 GROUP BY operation_key` + having + `
 ), totals AS (SELECT count(*) AS total FROM groups), chosen AS (
 SELECT * FROM groups ORDER BY latest DESC,anchor DESC
 LIMIT $2::bigint OFFSET least($3::bigint,(SELECT greatest(total-1,0)/$2*$2 FROM totals))
 )
 SELECT total,anchor,started,latest,events,operation_key,e.id,e.actor,e.action,e.target,e.detail,e.created_at
 FROM chosen CROSS JOIN totals
 CROSS JOIN LATERAL (
 SELECT DISTINCT ON (action,detail->>'outcome') id,actor,action,target,detail,created_at
 FROM visible WHERE operation_key=chosen.operation_key
 ORDER BY action,detail->>'outcome',created_at DESC,id DESC
 ) e ORDER BY latest DESC,anchor DESC,e.created_at,e.id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return result, auditPageError(err)
	}
	defer rows.Close()
	var group auditGroup
	flush := func() {
		if group.ID != 0 {
			result.Items = append(result.Items, group.summary())
		}
	}
	for rows.Next() {
		var anchor idgen.ID
		var key string
		var events int
		var start, last time.Time
		var event AuditRecord
		if err := rows.Scan(&result.Total, &anchor, &start, &last, &events, &key, &event.ID, &event.Actor, &event.Action, &event.Target, &event.Detail, &event.CreatedAt); err != nil {
			return result, ErrAuditUnavailable
		}
		if group.ID != anchor {
			flush()
			group = auditGroup{AuditOperationRecord: AuditOperationRecord{AuditRecord: AuditRecord{ID: anchor, CreatedAt: last}, StartedAt: start, EventCount: events}, key: key}
		}
		group.add(event)
	}
	if err := rows.Err(); err != nil {
		return result, auditPageError(err)
	}
	flush()
	result.Page = min(page, max(1, (result.Total+filter.Limit-1)/filter.Limit))
	return result, nil
}

func (s *Service) AuditTimeline(ctx context.Context, actor *User, id idgen.ID, page, limit int, token string) (AuditOperationPage[AuditRecord], error) {
	result := AuditOperationPage[AuditRecord]{Items: []AuditRecord{}, Page: page}
	filter := AuditFilter{Limit: limit}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snapshot, err := s.auditSnapshot(ctx, actor, &filter, page, token)
	if err != nil {
		return result, err
	}
	if id <= 0 {
		return result, ErrAuditQuery
	}
	rows, err := s.db.QueryContext(ctx, auditVisibility+`
 SELECT id,actor,action,target,detail,created_at,count(*) OVER()
 FROM visible WHERE operation_key=(SELECT operation_key FROM visible WHERE id=$2)
 ORDER BY created_at,id LIMIT $3 OFFSET $4`, snapshot, id, filter.Limit, int64(page-1)*int64(filter.Limit))
	if err != nil {
		return result, auditPageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var event AuditRecord
		if err := rows.Scan(&event.ID, &event.Actor, &event.Action, &event.Target, &event.Detail, &event.CreatedAt, &result.Total); err != nil {
			return result, ErrAuditUnavailable
		}
		result.Items = append(result.Items, event)
	}
	if err := rows.Err(); err != nil {
		return result, auditPageError(err)
	}
	return result, nil
}
