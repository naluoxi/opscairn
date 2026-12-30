package ailibrary

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type Page struct {
	Items  []File `json:"items"`
	Total  int    `json:"total"`
	Used   int64  `json:"used_bytes"`
	Limits Limits `json:"limits"`
}

func (s *Store) List(ctx context.Context, user idgen.ID, q, source string, page, limit int) (Page, error) {
	p := Page{Items: []File{}}
	if page < 1 || page > 10000000 || limit < 1 || limit > 200 || len(q) > 1024 || (source != "" && source != "upload" && source != "delivery") {
		return p, ErrInvalid
	}
	v, err := s.Limits(ctx)
	if err != nil {
		return p, err
	}
	p.Limits = v
	const match = `($2='' OR f.source=$2) AND strpos(lower(f.name),lower($3))>0`
	err = s.db.QueryRowContext(ctx, `SELECT coalesce(sum(size_bytes),0),count(*) FILTER(WHERE `+match+`) FROM ai_library_files f CROSS JOIN ai_library_settings WHERE f.user_id=$1 AND `+active, user, source, q).Scan(&p.Used, &p.Total)
	if err != nil {
		return p, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+fields+`,coalesce(link.conversation_id,0),coalesce(link.title,''),coalesce(link.turn_id,0)
 FROM ai_library_files f CROSS JOIN ai_library_settings LEFT JOIN LATERAL (
 SELECT conversation_id,c.title,turn_id FROM ai_library_refs r JOIN ai_conversations c ON c.id=r.conversation_id
 WHERE r.file_id=f.id AND c.user_id=f.user_id ORDER BY r.turn_id NULLS FIRST LIMIT 1) link ON true
 WHERE f.user_id=$1 AND `+active+" AND "+match+` ORDER BY f.created_at DESC,f.id DESC LIMIT $4 OFFSET $5`, user, source, q, limit, (page-1)*limit)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var f File
		if err = rows.Scan(f.targets(&f.ConversationID, &f.ConversationTitle, &f.TurnID)...); err != nil {
			return p, err
		}
		p.Items = append(p.Items, f)
	}
	return p, rows.Err()
}

type groupQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) Groups(ctx context.Context, tx *sql.Tx, ids []int64) (map[idgen.ID][]File, error) {
	groups := map[idgen.ID][]File{}
	if len(ids) == 0 || s == nil {
		return groups, nil
	}
	var q groupQuery = s.db
	if tx != nil {
		q = tx
	}
	rows, err := q.QueryContext(ctx, `SELECT `+fields+`,r.conversation_id,r.turn_id,r.kind FROM ai_library_files f
 JOIN ai_library_refs r ON f.id=r.file_id JOIN ai_turns t ON t.id=r.turn_id AND t.user_id=f.user_id AND r.conversation_id=t.conversation_id
 CROSS JOIN ai_library_settings WHERE r.turn_id=ANY($1::bigint[]) ORDER BY r.position,f.id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f File
		if err = rows.Scan(f.targets(&f.ConversationID, &f.TurnID, &f.Kind)...); err != nil {
			return nil, err
		}
		groups[f.TurnID] = append(groups[f.TurnID], f)
	}
	return groups, rows.Err()
}

func (s *Store) SaveImage(ctx context.Context, tx *sql.Tx, user, conversation, turn idgen.ID, media string, data []byte, pending *PendingImages) (idgen.ID, error) {
	if s == nil {
		return 0, ErrInvalid
	}
	id := s.ids.NewID()
	f := File{ID: id, Name: fmt.Sprintf("image-%d.%s", id, media[6:]), owner: user, ConversationID: conversation, TurnID: turn, Source: "upload", Kind: "image", MediaType: media, Size: int64(len(data))}
	if err := s.encrypt(ctx, &f, bytes.NewReader(data)); err != nil {
		return 0, err
	}
	if err := s.insert(ctx, tx, &f, false); err != nil {
		_ = s.remove(f.object)
		return 0, err
	}
	pending.objects = append(pending.objects, f.object)
	return id, nil
}

func (s *Store) Delete(ctx context.Context, tx *sql.Tx, user idgen.ID, ids []idgen.ID) error {
	if len(ids) == 0 || len(ids) > 500 {
		return ErrInvalid
	}
	values := make([]int64, len(ids))
	for i, id := range ids {
		values[i] = int64(id)
	}
	res, err := tx.ExecContext(ctx, `UPDATE ai_library_files SET wrapped_key=NULL,object_name=NULL WHERE user_id=$1 AND id=ANY($2::bigint[]) AND wrapped_key IS NOT NULL`, user, values)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != int64(len(ids)) {
		return authz.ErrNotFound
	}
	return nil
}

// Lock all affected files before dropping references. Concurrent reuse either
// acquires the lock first and keeps the file alive or sees it already deleted.
func (s *Store) UnlinkChat(ctx context.Context, tx *sql.Tx, user, chat idgen.ID) error {
	if _, err := tx.ExecContext(ctx, `SELECT id FROM ai_library_files WHERE user_id=$1 AND id IN
 (SELECT file_id FROM ai_library_refs WHERE conversation_id=$2) ORDER BY id FOR UPDATE`, user, chat); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM ai_library_files f WHERE f.user_id=$1 AND EXISTS
 (SELECT FROM ai_library_refs WHERE file_id=f.id AND conversation_id=$2)
 AND NOT EXISTS (SELECT FROM ai_library_refs WHERE file_id=f.id AND conversation_id<>$2)`, user, chat)
	return err
}

func (s *Store) Collect(ctx context.Context) error {
	for {
		rows, err := s.db.QueryContext(ctx, "SELECT object_name FROM ai_library_gc LIMIT 256")
		if err != nil {
			return err
		}
		var objects []string
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			objects = append(objects, name)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		if len(objects) == 0 {
			return nil
		}
		for _, name := range objects {
			if err = s.remove(name); err != nil {
				return err
			}
		}
		if _, err = s.db.ExecContext(ctx, "DELETE FROM ai_library_gc WHERE object_name=ANY($1::text[])", objects); err != nil {
			return err
		}
	}
}

func (s *Store) Cleanup(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE ai_library_files f SET wrapped_key=NULL,object_name=NULL FROM ai_library_settings
 WHERE f.wrapped_key IS NOT NULL AND retention_days>0 AND (`+expiry+`)<=now()`); err != nil {
		return err
	}
	return s.Collect(ctx)
}

func (s *Store) Maintain(ctx context.Context) {
	timer := time.NewTicker(15 * time.Minute)
	defer timer.Stop()
	for {
		if err := s.Cleanup(ctx); err != nil && ctx.Err() == nil {
			log.Print("AI library cleanup incomplete; will retry")
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}
