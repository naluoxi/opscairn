package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var (
	ErrAuditDenied = errors.New("无权查询审计")
	ErrAuditQuery  = errors.New("审计查询参数无效")
)

type AuditFilter struct {
	Start        *time.Time
	End          *time.Time
	Actor        string
	Source       string
	Action       string
	Target       string
	Limit        int
	Cursor       string
	ResourceType string
	ResourceName string
}

type AuditRecord struct {
	ID        idgen.ID        `json:"id"`
	Actor     string          `json:"actor"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"created_at"`
}

type AuditPage struct {
	Items      []AuditRecord `json:"items"`
	NextCursor string        `json:"next_cursor"`
}

type auditCursor struct {
	Version int       `json:"version"`
	AsOf    time.Time `json:"as_of"`
	Time    time.Time `json:"time"`
	ID      idgen.ID  `json:"id"`
	Filter  string    `json:"filter"`
}

func auditFilterHash(filter AuditFilter) string {
	value, _ := json.Marshal(struct {
		Start, End                 *time.Time
		Actor, Action, Target      string
		ResourceType, ResourceName string
		Limit                      int
		Source                     string `json:",omitempty"` // Preserve existing cursors without a source.
	}{filter.Start, filter.End, filter.Actor, filter.Action, filter.Target, filter.ResourceType, filter.ResourceName, filter.Limit, filter.Source})
	digest := sha256.Sum256(value)
	return hex.EncodeToString(digest[:])
}

// AuditRecords is separate from operational execution access. Every page checks
// the current enabled administrator, never a role supplied in a cursor.
func (s *Service) AuditRecords(ctx context.Context, actor *User, filter AuditFilter) (AuditPage, error) {
	page := AuditPage{Items: []AuditRecord{}}
	if actor == nil || actor.ID <= 0 {
		return page, ErrAuditDenied
	}
	var allowed bool
	var asOf time.Time
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin'),clock_timestamp()", actor.ID).Scan(&allowed, &asOf); err != nil {
		return page, ErrAuditUnavailable
	}
	if !allowed {
		return page, ErrAuditDenied
	}
	if filter.Limit == 0 {
		filter.Limit = 50
	}
	if strings.ContainsRune(filter.Actor+filter.Action+filter.Target+filter.ResourceName, 0) {
		return page, ErrAuditQuery
	}
	if filter.Source != "" && !slices.Contains(auditSourceCodes, filter.Source) {
		return page, ErrAuditQuery
	}
	if !knownAuditResourceType(filter.ResourceType) || len(filter.ResourceName) > 256 {
		return page, ErrAuditQuery
	}
	if filter.Limit < 1 || filter.Limit > 100 || len(filter.Actor) > 128 || len(filter.Action) > 128 || len(filter.Target) > 512 || len(filter.Cursor) > 2048 || (filter.Start != nil && filter.End != nil && filter.Start.After(*filter.End)) {
		return page, ErrAuditQuery
	}
	cursor := auditCursor{Version: 1, AsOf: asOf, Filter: auditFilterHash(filter)}
	if filter.Cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(filter.Cursor)
		if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Version != 1 || cursor.AsOf.IsZero() || cursor.Time.IsZero() || cursor.ID <= 0 || cursor.Time.After(cursor.AsOf) || cursor.Filter != auditFilterHash(filter) {
			return page, ErrAuditQuery
		}
	}
	where := []string{"created_at<=$1"}
	args := []any{cursor.AsOf}
	add := func(clause string, value any) {
		args = append(args, value)
		where = append(where, clause+"$"+strconv.Itoa(len(args)))
	}
	if filter.Start != nil {
		add("created_at>=", *filter.Start)
	}
	if filter.End != nil {
		add("created_at<=", *filter.End)
	}
	if filter.Actor != "" {
		add("actor=", filter.Actor)
	}
	if filter.Source != "" {
		args = append(args, filter.Source+".")
		where = append(where, "starts_with(action,$"+strconv.Itoa(len(args))+")")
	}
	if filter.Action != "" {
		add("action=", filter.Action)
	}
	if filter.Target != "" {
		add("target=", filter.Target)
	}
	if filter.ResourceType != "" {
		add("COALESCE(detail->>'resource_type','unknown')=", filter.ResourceType)
	}
	if filter.ResourceName != "" {
		pattern := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(filter.ResourceName)
		args = append(args, "%"+pattern+"%")
		parameter := "$" + strconv.Itoa(len(args))
		where = append(where, "(COALESCE(detail->>'resource_name','') ILIKE "+parameter+" OR COALESCE(detail->>'resource_context','') ILIKE "+parameter+")")
	}
	if filter.Cursor != "" {
		args = append(args, cursor.Time, cursor.ID)
		where = append(where, "(created_at,id)<($"+strconv.Itoa(len(args)-1)+",$"+strconv.Itoa(len(args))+")")
	}
	args = append(args, filter.Limit+1)
	query := "SELECT id,actor,action,target,detail,created_at FROM audit_logs WHERE " + strings.Join(where, " AND ") + " ORDER BY created_at DESC,id DESC LIMIT $" + strconv.Itoa(len(args))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return page, ErrAuditUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var record AuditRecord
		if err := rows.Scan(&record.ID, &record.Actor, &record.Action, &record.Target, &record.Detail, &record.CreatedAt); err != nil {
			return AuditPage{}, ErrAuditUnavailable
		}
		page.Items = append(page.Items, record)
	}
	if err := rows.Err(); err != nil {
		return AuditPage{}, ErrAuditUnavailable
	}
	if len(page.Items) > filter.Limit {
		page.Items = page.Items[:filter.Limit]
		last := page.Items[len(page.Items)-1]
		cursor.Time, cursor.ID = last.CreatedAt, last.ID
		data, _ := json.Marshal(cursor)
		page.NextCursor = base64.RawURLEncoding.EncodeToString(data)
	}
	return page, nil
}
