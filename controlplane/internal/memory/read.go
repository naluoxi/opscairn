package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

// Machine inheritance deliberately uses the current host.view facts used by
// authz.CanAccessHost: an enabled administrator, or an existing host_grants row.
// Other memory kinds retain their own authorization and do not acquire rights
// from associated hosts. Keep this predicate covered alongside host revocation.
const readAccess = `(u.enabled AND (
 (m.kind='personal' AND m.owner_id=u.id) OR
 (m.kind='machine' AND h.id IS NOT NULL AND h.removed_at IS NULL AND (u.role='admin' OR EXISTS (
   SELECT 1 FROM host_grants g WHERE g.host_id=m.host_id AND g.user_id=u.id))) OR
 (m.kind='environment' AND (u.role='admin' OR EXISTS (
   SELECT 1 FROM memory_readers mr WHERE mr.entry_id=m.id AND mr.user_id=u.id)))))`

const writeAccess = `(u.enabled AND ((m.kind='personal' AND m.owner_id=u.id) OR
 (m.kind IN ('machine','environment') AND u.role='admin')))`

type rowScanner interface {
	Scan(...any) error
}

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func entryColumns() string {
	return `m.id,m.kind,m.summary,m.body,m.fact_type,m.owner_id,
m.host_id,COALESCE(h.name,''),COALESCE((SELECT jsonb_agg(mh.host_id::text ORDER BY mh.host_id)
 FROM memory_entry_hosts mh WHERE mh.entry_id=m.id),'[]'::jsonb),m.version,
m.created_at,m.updated_at,m.deleted_at,m.source,` + writeAccess
}

func scanEntry(row rowScanner) (Entry, error) {
	return scanEntryExtra(row, nil)
}

func scanEntryExtra(row rowScanner, extra func(*Entry) []any) (Entry, error) {
	var entry Entry
	var host sql.NullInt64
	var related, source []byte
	dest := []any{&entry.ID, &entry.Kind, &entry.Summary, &entry.Body,
		&entry.FactType, &entry.OwnerID, &host, &entry.HostName, &related, &entry.Version,
		&entry.CreatedAt, &entry.UpdatedAt, &entry.DeletedAt, &source, &entry.CanWrite}
	if extra != nil {
		dest = append(dest, extra(&entry)...)
	}
	err := row.Scan(dest...)
	if err != nil {
		return Entry{}, err
	}
	if host.Valid {
		id := idgen.ID(host.Int64)
		entry.HostID = &id
	}
	if err := json.Unmarshal(related, &entry.RelatedHostIDs); err != nil {
		return Entry{}, err
	}
	if err := json.Unmarshal(source, &entry.Source); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func validKind(kind string) bool {
	return kind == Machine || kind == Personal || kind == Environment
}

func (s *Service) currentActor(ctx context.Context, q rowQuery, actor *auth.User, lock bool) (*auth.User, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, ErrDenied
	}
	query := `SELECT id,username,role,enabled FROM users WHERE id=$1 AND enabled`
	if lock {
		query += " FOR SHARE"
	}
	var current auth.User
	if err := q.QueryRowContext(ctx, query, actor.ID).Scan(&current.ID, &current.Username, &current.Role, &current.Enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDenied
		}
		return nil, err
	}
	return &current, nil
}

func readEntry(ctx context.Context, q rowQuery, actor idgen.ID, id idgen.ID, lock bool) (Entry, error) {
	query := `SELECT ` + entryColumns() + ` FROM memory_entries m
JOIN users u ON u.id=$1 LEFT JOIN hosts h ON h.id=m.host_id WHERE m.id=$2 AND ` + readAccess
	if lock {
		query += " FOR UPDATE OF m"
	}
	entry, err := scanEntry(q.QueryRowContext(ctx, query, actor, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, ErrNotFound
	}
	return entry, err
}

func (s *Service) Get(ctx context.Context, actor *auth.User, id idgen.ID) (Entry, error) {
	if id <= 0 {
		return Entry{}, ErrInvalid
	}
	current, err := s.currentActor(ctx, s.db, actor, false)
	if err != nil {
		return Entry{}, err
	}
	// Soft deletion does not erase read authorization: history and the result of
	// a just-completed AI delete must remain readable to the original audience.
	return readEntry(ctx, s.db, current.ID, id, false)
}

func (s *Service) List(ctx context.Context, actor *auth.User, opt ListOptions) (Page, error) {
	if (opt.Kind != "" && !validKind(opt.Kind)) || opt.HostID < 0 || opt.Offset < 0 || opt.Offset > 10000 ||
		opt.Limit < 0 || opt.Limit > 50 || !utf8.ValidString(opt.Query) || utf8.RuneCountInString(opt.Query) > MaxQueryRunes || strings.ContainsRune(opt.Query, 0) {
		return Page{}, ErrInvalid
	}
	current, err := s.currentActor(ctx, s.db, actor, false)
	if err != nil {
		return Page{}, err
	}
	if opt.Scope != nil {
		if opt.HostID > 0 {
			if err := checkHosts(ctx, s.db, current.ID, opt.Scope, map[idgen.ID]bool{opt.HostID: true}); err != nil {
				return Page{}, err
			}
		}
		opt.permitted, err = s.permittedHosts(ctx, current.ID, opt.Scope)
		if err != nil {
			return Page{}, err
		}
	}
	if opt.Limit == 0 {
		opt.Limit = 20
	}
	if opt.Hybrid && strings.TrimSpace(opt.Query) != "" {
		return s.search(ctx, current.ID, opt)
	}
	// Filtering is part of the SQL before pagination. No unauthorized collection
	// is loaded and passed to a model for filtering.
	column := ""
	join := ""
	var extra func(*Entry) []any
	args := []any{current.ID, opt.Kind, opt.HostID, opt.IncludeDeleted, opt.Query, "", opt.Limit + 1, opt.Offset}
	if !opt.Hybrid {
		column = `,CASE WHEN cfg.version IS NULL OR m.deleted_at IS NOT NULL OR NOT (SELECT EXISTS(
 SELECT 1 FROM pg_extension WHERE extname='vector')) THEN 'disabled'
 WHEN i.entry_id IS NULL OR (i.status='processing' AND i.lease_until<=now()) THEN 'pending'
 ELSE i.status END,COALESCE(i.failure_reason,'')`
		join = `LEFT JOIN system_settings cfg ON cfg.key=$9 AND cfg.value @> '{"enabled":true}'
LEFT JOIN memory_embedding_indexes i ON i.entry_id=m.id AND i.entry_version=m.version AND i.config_version=cfg.version`
		extra = func(entry *Entry) []any { return []any{&entry.EmbeddingStatus, &entry.EmbeddingFailure} }
		args = append(args, systemsettings.MemoryEmbeddingKey)
	}
	query := `SELECT ` + entryColumns() + column + ` FROM memory_entries m
JOIN users u ON u.id=$1 LEFT JOIN hosts h ON h.id=m.host_id ` + join + ` WHERE ` + readAccess + opt.hostFilter(&args) + `
AND ($2='' OR m.kind=$2) AND ($3::bigint=0 OR m.host_id=$3 OR EXISTS (
 SELECT 1 FROM memory_entry_hosts mh WHERE mh.entry_id=m.id AND mh.host_id=$3))
AND ($4 OR m.deleted_at IS NULL) AND ($5='' OR m.summary ILIKE $6 ESCAPE '\' OR m.body ILIKE $6 ESCAPE '\')
ORDER BY m.updated_at DESC,m.id DESC LIMIT $7 OFFSET $8`
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(opt.Query)
	args[5] = "%" + escaped + "%"
	return s.readPage(ctx, opt, query, extra, args...)
}

func (s *Service) readPage(ctx context.Context, opt ListOptions, query string, extra func(*Entry) []any, args ...any) (Page, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	page := Page{Items: []Entry{}}
	for rows.Next() {
		entry, err := scanEntryExtra(rows, extra)
		if err != nil {
			return Page{}, err
		}
		page.Items = append(page.Items, entry)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	if len(page.Items) > opt.Limit {
		next := opt.Offset + opt.Limit
		page.NextOffset = &next
		page.Items = page.Items[:opt.Limit]
	}
	return page, nil
}

func (s *Service) CanAccessMemory(ctx context.Context, actor *auth.User, kind authz.MemoryKind, memoryID string) (bool, error) {
	id, err := strconv.ParseInt(memoryID, 10, 64)
	if err != nil || id <= 0 || fmt.Sprint(id) != memoryID {
		return false, nil
	}
	entry, err := s.Get(ctx, actor, idgen.ID(id))
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrDenied) {
		return false, nil
	}
	return err == nil && entry.Kind == string(kind), err
}

func (s *Service) CheckRefs(ctx context.Context, actor *auth.User, ids []idgen.ID) error {
	current, err := s.currentActor(ctx, s.db, actor, false)
	if err != nil {
		return err
	}
	unique := make(map[idgen.ID]bool, len(ids))
	values := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return ErrDenied
		}
		if !unique[id] {
			unique[id] = true
			values = append(values, int64(id))
		}
	}
	if len(values) == 0 {
		return nil
	}
	var count int
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM memory_entries m
JOIN users u ON u.id=$1 LEFT JOIN hosts h ON h.id=m.host_id
WHERE m.id=ANY($2::bigint[]) AND `+readAccess, current.ID, values).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(values) {
		return ErrDenied
	}
	return nil
}

// VisitPersonalSnapshot streams the owner's active personal entries in stable ID order.
// The caller may stop when even the summary representation would exceed its budget.
func (s *Service) VisitPersonalSnapshot(ctx context.Context, actor *auth.User, visit func(Entry) bool) error {
	if actor == nil || actor.ID <= 0 {
		return ErrDenied
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.summary,m.body FROM memory_entries m
JOIN users u ON u.id=m.owner_id AND u.enabled WHERE m.kind='personal' AND m.owner_id=$1 AND m.deleted_at IS NULL ORDER BY m.id`, actor.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var entry Entry
		if err := rows.Scan(&entry.ID, &entry.Summary, &entry.Body); err != nil {
			return err
		}
		if !visit(entry) {
			break
		}
	}
	return rows.Err()
}
