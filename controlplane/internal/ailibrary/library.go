package ailibrary

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var ErrUnconfirmed = errors.New("file publication unconfirmed")

type Limits struct {
	MaxBytes      int64 `json:"max_bytes"`
	QuotaBytes    int64 `json:"quota_bytes"`
	RetentionDays int   `json:"retention_days"`
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func limits(ctx context.Context, q queryer) (v Limits, err error) {
	err = q.QueryRowContext(ctx, "SELECT max_bytes,quota_bytes,retention_days FROM ai_library_settings").Scan(&v.MaxBytes, &v.QuotaBytes, &v.RetentionDays)
	return
}

func (s *Store) Limits(ctx context.Context) (Limits, error) {
	if s == nil {
		return Limits{}, ErrInvalid
	}
	return limits(ctx, s.db)
}

func (s *Store) Configure(ctx context.Context, tx *sql.Tx, v Limits) error {
	if v.MaxBytes < 1<<20 || v.MaxBytes > 1<<30 || v.QuotaBytes < 1<<20 || v.QuotaBytes > 1<<40 || v.RetentionDays < 0 || v.RetentionDays > 36500 {
		return ErrInvalid
	}
	_, err := tx.ExecContext(ctx, `UPDATE ai_library_settings SET max_bytes=$1,quota_bytes=$2,retention_days=$3,
 retention_start=CASE WHEN retention_days=0 AND $3>0 THEN now() ELSE retention_start END`, v.MaxBytes, v.QuotaBytes, v.RetentionDays)
	return err
}

const expiry = `CASE WHEN retention_days>0 THEN greatest(f.created_at,retention_start)+retention_days*interval '24 hours' END`
const active = `f.wrapped_key IS NOT NULL AND (retention_days=0 OR (` + expiry + `)>now())`
const fields = `f.id,f.user_id,f.name,f.size_bytes,f.media_type,f.source,f.created_at,f.origin_host,coalesce(f.object_name,''),f.wrapped_key,` + expiry + `,NOT (` + active + `)`

func (f *File) targets(extra ...any) []any {
	return append([]any{&f.ID, &f.owner, &f.Name, &f.Size, &f.MediaType, &f.Source, &f.CreatedAt, &f.OriginHost, &f.object, &f.wrapped, &f.ExpiresAt, &f.Deleted}, extra...)
}

func (s *Store) Stat(ctx context.Context, user, conversation, id idgen.ID) (File, error) {
	if conversation <= 0 {
		return File{}, authz.ErrDenied
	}
	return stat(ctx, s.db, user, conversation, id, false)
}

func stat(ctx context.Context, q queryer, user, conversation, id idgen.ID, lock bool) (File, error) {
	var f File
	query := `SELECT ` + fields + ` FROM ai_library_files f CROSS JOIN ai_library_settings WHERE f.id=$1 AND f.user_id=$2 AND ` + active + `
 AND EXISTS(SELECT FROM users WHERE id=$2 AND enabled)
 AND ($3::bigint=0 OR EXISTS(SELECT FROM ai_library_refs r JOIN ai_conversations c ON c.id=r.conversation_id WHERE r.file_id=f.id AND c.id=$3 AND c.user_id=$2))`
	if lock {
		query += " FOR UPDATE OF f"
	}
	err := q.QueryRowContext(ctx, query, id, user, conversation).Scan(f.targets()...)
	if errors.Is(err, sql.ErrNoRows) {
		err = authz.ErrNotFound
	}
	return f, err
}

func (s *Store) Open(ctx context.Context, user, conversation, id idgen.ID) (File, io.ReadCloser, error) {
	f, err := s.Stat(ctx, user, conversation, id)
	if err != nil {
		return File{}, nil, err
	}
	r, err := s.Reader(f)
	return f, r, err
}

func (s *Store) Owned(ctx context.Context, user, id idgen.ID) (File, error) {
	return stat(ctx, s.db, user, 0, id, false)
}

func (s *Store) Upload(ctx context.Context, user idgen.ID, name string, body io.Reader, size int64) (File, error) {
	return s.SaveUpload(ctx, user, name, body, size, nil)
}

func (s *Store) Deliver(ctx context.Context, user, conversation idgen.ID, name string, body io.Reader, size int64) (File, error) {
	return s.DeliverAsset(ctx, user, conversation, 0, name, body, size)
}

func (s *Store) DeliverAsset(ctx context.Context, user, conversation, host idgen.ID, name string, body io.Reader, size int64) (File, error) {
	if conversation <= 0 {
		return File{}, authz.ErrDenied
	}
	return s.save(ctx, File{owner: user, ConversationID: conversation, OriginHost: host, Name: name, Size: size, Source: "delivery", Kind: "delivery"}, body, nil)
}

func checkSize(ctx context.Context, q queryer, user idgen.ID, size int64) error {
	v, err := limits(ctx, q)
	if err != nil {
		return err
	}
	if size < 0 {
		return ErrInvalid
	}
	if size > v.MaxBytes {
		return ErrTooLarge
	}
	var used int64
	if err = q.QueryRowContext(ctx, `SELECT coalesce(sum(f.size_bytes),0) FROM ai_library_files f CROSS JOIN ai_library_settings WHERE user_id=$1 AND `+active, user).Scan(&used); err != nil {
		return err
	}
	if used+size > v.QuotaBytes {
		return ErrQuota
	}
	return nil
}

type BeforePublish func(*sql.Tx, idgen.ID) error

func (s *Store) SaveUpload(ctx context.Context, user idgen.ID, name string, body io.Reader, size int64, before BeforePublish) (File, error) {
	if !validName(name) {
		return File{}, ErrInvalid
	}
	return s.save(ctx, File{owner: user, Name: name, Size: size, Source: "upload"}, body, before)
}

func (s *Store) save(ctx context.Context, f File, body io.Reader, before BeforePublish) (File, error) {
	if s == nil {
		return File{}, ErrInvalid
	}
	if err := checkSize(ctx, s.db, f.owner, f.Size); err != nil {
		return File{}, err
	}
	f.ID = s.ids.NewID()
	if err := s.encrypt(ctx, &f, body); err != nil {
		return File{}, err
	}
	published := false
	defer func() {
		if !published {
			_ = s.remove(f.object)
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return File{}, err
	}
	defer tx.Rollback()
	if f.ConversationID != 0 {
		err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT id FROM ai_turns WHERE conversation_id=$1 AND status='running' ORDER BY id DESC LIMIT 1),0)
 FROM ai_conversations WHERE id=$1 AND user_id=$2 AND NOT archived FOR KEY SHARE`, f.ConversationID, f.owner).Scan(&f.TurnID)
		if err != nil {
			return File{}, authz.ErrDenied
		}
	}
	if err = s.insert(ctx, tx, &f, false); err != nil {
		return File{}, err
	}
	if before != nil {
		if err = before(tx, f.ID); err != nil {
			return File{}, err
		}
	}
	published = true // An ambiguous commit must never discard the ciphertext.
	if err = tx.Commit(); err != nil {
		return File{}, ErrUnconfirmed
	}
	s.published(f.object)
	return f, nil
}

func (s *Store) insert(ctx context.Context, tx *sql.Tx, f *File, migration bool) error {
	if !migration {
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT enabled FROM users WHERE id=$1 FOR NO KEY UPDATE", f.owner).Scan(&enabled); err != nil || !enabled {
			return authz.ErrDenied
		}
		if err := checkSize(ctx, tx, f.owner, f.Size); err != nil {
			return err
		}
	}
	if f.CreatedAt.IsZero() {
		f.CreatedAt = time.Now()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO ai_library_files(id,user_id,name,size_bytes,media_type,source,created_at,origin_host,object_name,wrapped_key) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, f.ID, f.owner, f.Name, f.Size, f.MediaType, f.Source, f.CreatedAt, f.OriginHost, f.object, f.wrapped)
	if err == nil && f.ConversationID != 0 {
		err = reference(ctx, tx, *f, 0)
	}
	return err
}

func reference(ctx context.Context, tx *sql.Tx, f File, pos int) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ai_library_refs(file_id,conversation_id,turn_id,kind,position) VALUES($1,$2,NULLIF($3::bigint,0),$4,$5)`, f.ID, f.ConversationID, f.TurnID, f.Kind, pos)
	return err
}

func (s *Store) Link(ctx context.Context, tx *sql.Tx, user, conversation, turn idgen.ID, ids []idgen.ID) ([]File, error) {
	if len(ids) > 16 {
		return nil, ErrInvalid
	}
	var valid bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM ai_turns t JOIN ai_conversations c ON c.id=t.conversation_id
 WHERE t.id=$1 AND t.conversation_id=$2 AND t.user_id=$3 AND c.user_id=$3 AND NOT c.archived AND t.source='user')`, turn, conversation, user).Scan(&valid); err != nil {
		return nil, err
	}
	if !valid {
		return nil, authz.ErrDenied
	}
	files := make([]File, 0, len(ids))
	seen := map[idgen.ID]bool{}
	for i, id := range ids {
		if id <= 0 || seen[id] {
			return nil, ErrInvalid
		}
		seen[id] = true
		f, err := stat(ctx, tx, user, 0, id, true)
		if err != nil {
			return nil, err
		}
		f.ConversationID, f.TurnID, f.Kind = conversation, turn, "attachment"
		if err = reference(ctx, tx, f, i); err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}
