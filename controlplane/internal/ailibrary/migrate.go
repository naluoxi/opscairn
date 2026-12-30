package ailibrary

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Migrate runs under the schema lock. Read back every synced object before
// allowing the transaction to drop the original blobs and record the upgrade.
func (s *Store) Migrate(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "LOCK TABLE ai_images,ai_workspace_files IN ACCESS EXCLUSIVE MODE"); err != nil {
		return err
	}
	var objects []string
	hasDeliveries := false
	complete := false
	defer func() {
		if !complete {
			for _, name := range objects {
				_ = s.remove(name)
			}
		}
	}()
	for _, image := range []bool{true, false} {
		var last idgen.ID
		for {
			var f File
			var encrypted []byte
			var err error
			var binding string
			if image {
				err = tx.QueryRowContext(ctx, `SELECT i.id,c.user_id,t.conversation_id,i.turn_id,t.created_at,i.media_type,i.encrypted_data
     FROM ai_images i JOIN ai_turns t ON t.id=i.turn_id JOIN ai_conversations c ON c.id=t.conversation_id
     WHERE i.id>$1 ORDER BY i.id LIMIT 1`, last).Scan(&f.ID, &f.owner, &f.ConversationID, &f.TurnID, &f.CreatedAt, &f.MediaType, &encrypted)
				f.Name = fmt.Sprintf("image-%d.%s", f.ID, strings.TrimPrefix(f.MediaType, "image/"))
				f.Source, f.Kind = "upload", "image"
				binding = fmt.Sprintf("ai-image:%d", f.ID)
			} else {
				err = tx.QueryRowContext(ctx, `SELECT w.id,c.user_id,c.id,c.updated_at,w.name,w.encrypted_data FROM ai_workspace_files w
    JOIN ai_conversations c ON c.id=w.conversation_id WHERE w.id>$1 ORDER BY w.id LIMIT 1`, last).Scan(&f.ID, &f.owner, &f.ConversationID, &f.CreatedAt, &f.Name, &encrypted)
				f.Source, f.Kind = "delivery", "delivery"
				binding = fmt.Sprintf("ai-workspace-file:%d", f.ID)
			}
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			if s.vault == nil {
				return credential.ErrUnavailable
			}
			data, err := s.vault.Open(binding, encrypted)
			if err != nil {
				return fmt.Errorf("open %s: %w", binding, err)
			}
			f.Size = int64(len(data))
			err = s.migrateFile(ctx, tx, &f, data)
			clear(data)
			if f.object != "" {
				objects = append(objects, f.object)
			}
			if err != nil {
				return fmt.Errorf("migrate %s: %w", binding, err)
			}
			if !image {
				hasDeliveries = true
			}
			last = f.ID
		}
	}

	if hasDeliveries {
		if err := s.restoreDeliveryTurns(ctx, tx); err != nil {
			return err
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ai_images)+(SELECT count(*) FROM ai_workspace_files)=(SELECT count(*) FROM ai_library_files)`).Scan(&complete); err != nil {
		return err
	}
	if !complete {
		return errors.New("incomplete library migration")
	}
	return nil
}

func (s *Store) migrateFile(ctx context.Context, tx *sql.Tx, f *File, data []byte) error {
	if err := s.encrypt(ctx, f, bytes.NewReader(data)); err != nil {
		return err
	}
	r, err := s.Reader(*f)
	if err != nil {
		return err
	}
	defer r.Close()
	check, err := io.ReadAll(io.LimitReader(r, f.Size+1))
	defer clear(check)
	if err != nil {
		return err
	}
	if !bytes.Equal(check, data) {
		return errors.New("library integrity check failed")
	}
	return s.insert(ctx, tx, f, true)
}

// Earlier delivery rows only recorded the chat. Recover exact message links
// where a completed tool result is available, keeping interrupted exports
// downloadable even if no matching tool result was ever committed.
func (s *Store) restoreDeliveryTurns(ctx context.Context, tx *sql.Tx) error {
	var last idgen.ID
	for {
		var id, turn, chat idgen.ID
		var encrypted []byte
		var created time.Time
		err := tx.QueryRowContext(ctx, `SELECT a.id,a.turn_id,t.conversation_id,a.encrypted_result,a.created_at
 FROM ai_tool_calls a JOIN ai_turns t ON t.id=a.turn_id
 WHERE a.name='workspace_export' AND a.encrypted_result IS NOT NULL AND a.id>$1 ORDER BY a.id LIMIT 1`, last).Scan(&id, &turn, &chat, &encrypted, &created)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		last = id
		raw, err := s.vault.Open(fmt.Sprintf("ai-tool-result:%d", id), encrypted)
		if err != nil {
			continue
		}
		var result struct {
			Attachment struct {
				ID idgen.ID `json:"id"`
			} `json:"attachment"`
		}
		err = json.Unmarshal(raw, &result)
		clear(raw)
		if err != nil || result.Attachment.ID <= 0 {
			continue
		}
		_, err = tx.ExecContext(ctx, `WITH linked AS (UPDATE ai_library_refs SET turn_id=$1 WHERE conversation_id=$2 AND file_id=$3 AND kind='delivery' AND turn_id IS NULL RETURNING file_id)
 UPDATE ai_library_files SET created_at=$4 WHERE id IN (SELECT file_id FROM linked)`, turn, chat, result.Attachment.ID, created)
		if err != nil {
			return err
		}
	}
}
