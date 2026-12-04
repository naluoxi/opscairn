package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Service) History(ctx context.Context, actor *auth.User, id idgen.ID) ([]Revision, error) {
	entry, err := s.Get(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT version,action,COALESCE(actor_id,0),actor_name,created_at,snapshot
FROM memory_entry_versions WHERE entry_id=$1 ORDER BY version DESC LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Revision{}
	for rows.Next() {
		var revision Revision
		var raw []byte
		if err := rows.Scan(&revision.Version, &revision.Action, &revision.ActorID, &revision.ActorName, &revision.CreatedAt, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &revision.Entry); err != nil {
			return nil, err
		}
		revision.Entry.CanWrite = entry.CanWrite
		result = append(result, revision)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The snapshot must not outlive a grant revoked while history was loaded.
	if err := s.CheckRefs(ctx, actor, []idgen.ID{id}); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) Restore(ctx context.Context, actor *auth.User, id idgen.ID, expectedVersion, targetRevision idgen.Long, source Source) (Mutation, error) {
	if id <= 0 || expectedVersion <= 0 || targetRevision < 0 {
		return Mutation{}, ErrInvalid
	}
	input := struct {
		ID       idgen.ID
		Version  idgen.Long
		Revision idgen.Long
	}{id, expectedVersion, targetRevision}
	m, replay, err := s.beginMutation(ctx, actor, source, "restore", input)
	if replay != nil {
		return *replay, nil
	}
	if err != nil {
		return Mutation{}, err
	}
	defer m.tx.Rollback()
	current, err := readEntry(ctx, m.tx, m.actor.ID, id, true)
	if err != nil {
		return Mutation{}, err
	}
	if !current.CanWrite {
		return Mutation{}, ErrDenied
	}
	if current.Version != expectedVersion {
		return Mutation{}, ErrConflict
	}
	target := current
	if targetRevision > 0 {
		var encoded []byte
		err := m.tx.QueryRowContext(ctx, `SELECT snapshot FROM memory_entry_versions WHERE entry_id=$1 AND version=$2`, id, targetRevision).Scan(&encoded)
		if errors.Is(err, sql.ErrNoRows) {
			return Mutation{}, ErrNotFound
		}
		if err != nil {
			return Mutation{}, err
		}
		if err := json.Unmarshal(encoded, &target); err != nil {
			return Mutation{}, err
		}
		if target.DeletedAt != nil || target.ID != current.ID || target.Kind != current.Kind ||
			target.OwnerID != current.OwnerID || !reflect.DeepEqual(target.HostID, current.HostID) {
			return Mutation{}, ErrInvalid
		}
	}
	if current.DeletedAt == nil && current.Summary == target.Summary && current.Body == target.Body &&
		current.FactType == target.FactType && reflect.DeepEqual(current.RelatedHostIDs, target.RelatedHostIDs) {
		return m.finish(ctx, current, false, "", nil)
	}
	if err := m.checkRelated(ctx, target.RelatedHostIDs, current.RelatedHostIDs); err != nil {
		return Mutation{}, err
	}
	encodedSource, _ := json.Marshal(source)
	if _, err := m.tx.ExecContext(ctx, `UPDATE memory_entries SET summary=$2,body=$3,fact_type=$4,
deleted_at=NULL,version=version+1,source=$5::jsonb,updated_at=clock_timestamp() WHERE id=$1`,
		id, target.Summary, target.Body, target.FactType, string(encodedSource)); err != nil {
		return Mutation{}, err
	}
	if err := m.setRelated(ctx, id, target.RelatedHostIDs); err != nil {
		return Mutation{}, err
	}
	entry, err := readEntry(ctx, m.tx, m.actor.ID, id, false)
	if err != nil {
		return Mutation{}, err
	}
	return m.finish(ctx, entry, true, "restored", []string{"summary", "body", "fact_type", "related_hosts", "deleted_at"})
}

func readers(ctx context.Context, tx *sql.Tx, id idgen.ID) ([]idgen.ID, error) {
	rows, err := tx.QueryContext(ctx, "SELECT r.user_id FROM memory_readers r JOIN users u ON u.id=r.user_id WHERE r.entry_id=$1 AND u.removed_at IS NULL ORDER BY r.user_id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []idgen.ID{}
	for rows.Next() {
		var value idgen.ID
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		ids = append(ids, value)
	}
	return ids, rows.Err()
}

func (s *Service) Readers(ctx context.Context, actor *auth.User, id idgen.ID) ([]idgen.ID, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := s.currentActor(ctx, tx, actor, true)
	if err != nil {
		return nil, err
	}
	entry, err := readEntry(ctx, tx, current.ID, id, false)
	if err != nil {
		return nil, err
	}
	if entry.Kind != Environment || current.Role != "admin" {
		return nil, ErrDenied
	}
	return readers(ctx, tx, id)
}

func (s *Service) SetReaders(ctx context.Context, actor *auth.User, id idgen.ID, version idgen.Long, userIDs []idgen.ID) (Entry, error) {
	if id <= 0 || version <= 0 {
		return Entry{}, ErrInvalid
	}
	ids, err := canonicalIDs(userIDs)
	if err != nil {
		return Entry{}, err
	}
	m, _, err := s.beginMutation(ctx, actor, Source{Kind: "manual"}, "share", ids)
	if err != nil {
		return Entry{}, err
	}
	defer m.tx.Rollback()
	current, err := readEntry(ctx, m.tx, m.actor.ID, id, true)
	if err != nil {
		return Entry{}, err
	}
	if current.Kind != Environment || m.actor.Role != "admin" {
		return Entry{}, ErrDenied
	}
	if current.Version != version || current.DeletedAt != nil {
		return Entry{}, ErrConflict
	}
	previous, err := readers(ctx, m.tx, id)
	if err != nil {
		return Entry{}, err
	}
	if reflect.DeepEqual(previous, ids) {
		return current, nil
	}
	for _, user := range ids {
		var enabled bool
		if err := m.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled)", user).Scan(&enabled); err != nil {
			return Entry{}, err
		}
		if !enabled {
			return Entry{}, ErrInvalid
		}
	}
	if _, err := m.tx.ExecContext(ctx, "DELETE FROM memory_readers WHERE entry_id=$1", id); err != nil {
		return Entry{}, err
	}
	for _, user := range ids {
		if _, err := m.tx.ExecContext(ctx, "INSERT INTO memory_readers(entry_id,user_id) VALUES($1,$2)", id, user); err != nil {
			return Entry{}, databaseError(err)
		}
	}
	if _, err := m.tx.ExecContext(ctx, `UPDATE memory_entries SET version=version+1,
source='{"kind":"manual"}'::jsonb,updated_at=clock_timestamp() WHERE id=$1`, id); err != nil {
		return Entry{}, err
	}
	entry, err := readEntry(ctx, m.tx, m.actor.ID, id, false)
	if err != nil {
		return Entry{}, err
	}
	result, err := m.finish(ctx, entry, true, "shared", []string{"readers"})
	return result.Entry, err
}

func (s *Service) ChangesForTurn(ctx context.Context, actor *auth.User, conversation, turn idgen.ID) ([]Change, error) {
	current, err := s.currentActor(ctx, s.db, actor, false)
	if err != nil {
		return nil, err
	}
	var owned bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ai_turns t
JOIN ai_conversations c ON c.id=t.conversation_id
WHERE t.id=$1 AND c.id=$2 AND c.user_id=$3 AND t.user_id=$3)`, turn, conversation, current.ID).Scan(&owned); err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrDenied
	}
	rows, err := s.db.QueryContext(ctx, `SELECT entry_id,version,action,snapshot FROM memory_entry_versions
WHERE conversation_id=$1 AND turn_id=$2 AND actor_id=$3 AND source_kind='ai'
ORDER BY entry_id,version`, conversation, turn, current.ID)
	if err != nil {
		return nil, err
	}
	type turnChange struct {
		change Change
		first  idgen.Long
	}
	entries := []turnChange{}
	for rows.Next() {
		var id idgen.ID
		var version idgen.Long
		var action string
		var snapshot []byte
		if err := rows.Scan(&id, &version, &action, &snapshot); err != nil {
			rows.Close()
			return nil, err
		}
		var after Entry
		if err := json.Unmarshal(snapshot, &after); err != nil {
			rows.Close()
			return nil, err
		}
		change := Change{ID: id, Kind: after.Kind, Summary: after.Summary, Action: action, Version: version, After: after}
		// Only adjacent successful revisions form one attributable change. An
		// intervening manual write, another turn or a sharing change starts a
		// new segment; its content must not be claimed as this turn's work.
		if len(entries) > 0 && entries[len(entries)-1].change.ID == id &&
			entries[len(entries)-1].change.Version+1 == version {
			entries[len(entries)-1].change = change
		} else {
			entries = append(entries, turnChange{change: change, first: version})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	result := []Change{}
	for _, item := range entries {
		visible, err := s.Get(ctx, current, item.change.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		item.change.After.CanWrite = visible.CanWrite
		if item.first > 1 {
			var snapshot []byte
			if err := s.db.QueryRowContext(ctx, `SELECT snapshot FROM memory_entry_versions WHERE entry_id=$1 AND version=$2`,
				item.change.ID, item.first-1).Scan(&snapshot); err != nil {
				return nil, err
			}
			var before Entry
			if err := json.Unmarshal(snapshot, &before); err != nil {
				return nil, err
			}
			before.CanWrite = visible.CanWrite
			item.change.Before = &before
		}
		if item.change.Before == nil {
			if item.change.After.DeletedAt != nil {
				continue // Created and removed in this round: no net memory remains.
			}
			item.change.Action = "created"
		} else {
			before, after := item.change.Before, &item.change.After
			if (before.DeletedAt == nil) == (after.DeletedAt == nil) && before.Summary == after.Summary &&
				before.Body == after.Body && before.FactType == after.FactType && reflect.DeepEqual(before.RelatedHostIDs, after.RelatedHostIDs) {
				continue
			}
			if after.DeletedAt != nil {
				item.change.Action = "deleted"
			} else if before.DeletedAt != nil {
				item.change.Action = "restored"
			} else {
				item.change.Action = "updated"
			}
		}
		result = append(result, item.change)
	}
	return result, nil
}
