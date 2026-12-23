package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type mutationTx struct {
	service *Service
	tx      *sql.Tx
	actor   *auth.User
	source  Source
	hosts   map[idgen.ID]bool
	key     string
	hash    string
}

func canonicalIDs(ids []idgen.ID) ([]idgen.ID, error) {
	if len(ids) > 64 {
		return nil, ErrInvalid
	}
	out := append([]idgen.ID{}, ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	for i, id := range out {
		if id <= 0 || (i > 0 && id == out[i-1]) {
			return nil, ErrInvalid
		}
	}
	return out, nil
}

func validateSave(input SaveInput) (SaveInput, error) {
	if input.ID < 0 || input.Version < 0 || input.HostID < 0 ||
		(input.ID == 0 && (!validKind(input.Kind) || input.Version != 0)) ||
		(input.ID > 0 && (input.Version == 0 || (input.Kind != "" && !validKind(input.Kind)))) ||
		!utf8.ValidString(input.Content) ||
		strings.ContainsRune(input.Content, 0) ||
		len(input.Content) > MaxContent || strings.TrimSpace(input.Content) == "" {
		return SaveInput{}, ErrInvalid
	}
	if input.FactType == "" {
		input.FactType = "fact"
	}
	if input.FactType != "fact" && input.FactType != "historical" && input.FactType != "hypothesis" {
		return SaveInput{}, ErrInvalid
	}
	if input.RelatedHostIDs != nil {
		ids, err := canonicalIDs(input.RelatedHostIDs)
		if err != nil {
			return SaveInput{}, err
		}
		input.RelatedHostIDs = ids
	}
	return input, nil
}

func sourceKey(ctx context.Context, tx *sql.Tx, actor *auth.User, source Source, action string) (string, error) {
	if source.Kind == "manual" {
		if source.ConversationID != 0 || source.TurnID != 0 || source.ToolCallID != "" ||
			len(source.RequestID) > 200 || !utf8.ValidString(source.RequestID) || strings.ContainsAny(source.RequestID, "\x00\r\n") {
			return "", ErrInvalid
		}
		if source.RequestID == "" {
			return "", nil
		}
		return "manual:" + source.RequestID, nil
	}
	if source.Kind == "mcp" {
		id, err := strconv.ParseInt(source.ToolCallID, 10, 64)
		if err != nil || id <= 0 || fmt.Sprint(id) != source.ToolCallID || source.RequestID != "" || source.ConversationID != 0 || source.TurnID != 0 || (action != "save" && action != "delete") {
			return "", ErrInvalid
		}
		if source.grant == nil || source.grant.scope == nil || source.grant.check == nil || source.grant.check(ctx) != nil {
			return "", ErrDenied
		}
		return "mcp:" + source.ToolCallID, nil
	}
	if source.Kind != "ai" || source.RequestID != "" || source.ConversationID <= 0 || source.TurnID <= 0 {
		return "", ErrInvalid
	}
	callID, err := strconv.ParseInt(source.ToolCallID, 10, 64)
	if err != nil || callID <= 0 || fmt.Sprint(callID) != source.ToolCallID {
		return "", ErrInvalid
	}
	name := "memory_save"
	if action == "delete" {
		name = "memory_delete"
	} else if action != "save" {
		return "", ErrInvalid
	}
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ai_tool_calls tc
JOIN ai_turns t ON t.id=tc.turn_id JOIN ai_conversations c ON c.id=t.conversation_id
WHERE tc.id=$1 AND tc.turn_id=$2 AND t.conversation_id=$3 AND t.user_id=$4 AND c.user_id=$4 AND tc.name=$5)`,
		callID, source.TurnID, source.ConversationID, actor.ID, name).Scan(&valid)
	if err != nil {
		return "", err
	}
	if !valid {
		return "", ErrDenied
	}
	return fmt.Sprintf("ai:%d:%d:%s", source.ConversationID, source.TurnID, source.ToolCallID), nil
}

func (s *Service) beginMutation(ctx context.Context, actor *auth.User, source Source, action string, input any) (*mutationTx, *Mutation, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	current, err := s.currentActor(ctx, tx, actor, true)
	if err != nil {
		tx.Rollback()
		return nil, nil, err
	}
	key, err := sourceKey(ctx, tx, current, source, action)
	if err != nil {
		tx.Rollback()
		return nil, nil, err
	}
	raw, err := json.Marshal(struct {
		Action string `json:"action"`
		Input  any    `json:"input"`
	}{action, input})
	if err != nil {
		tx.Rollback()
		return nil, nil, err
	}
	digest := sha256.Sum256(raw)
	m := &mutationTx{service: s, tx: tx, actor: current, source: source, key: key, hash: hex.EncodeToString(digest[:])}
	if key == "" {
		return m, nil, nil
	}
	// One original request, including concurrent repeats of a create, is
	// serialized without changing the content or inventing another request ID.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, fmt.Sprintf("memory:%d:%s", current.ID, key)); err != nil {
		tx.Rollback()
		return nil, nil, err
	}
	var hash string
	var encoded []byte
	err = tx.QueryRowContext(ctx, `SELECT request_hash,result FROM memory_mutations WHERE actor_id=$1 AND request_key=$2`, current.ID, key).Scan(&hash, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil, nil
	}
	if err != nil {
		tx.Rollback()
		return nil, nil, err
	}
	defer tx.Rollback()
	if hash != m.hash {
		return nil, nil, ErrConflict
	}
	var result Mutation
	if err := json.Unmarshal(encoded, &result); err != nil {
		return nil, nil, err
	}
	visible, err := readEntry(ctx, tx, current.ID, result.Entry.ID, false)
	if err != nil {
		return nil, nil, err
	}
	if err := m.checkGrant(ctx, visible, result.Entry); err != nil {
		return nil, nil, err
	}
	result.Entry.CanWrite = visible.CanWrite
	result.Replayed = true
	return nil, &result, nil
}

func (m *mutationTx) record(ctx context.Context, entry Entry, action string, changedFields []string) error {
	snapshot, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	var conversation, turn any
	if m.source.Kind == "ai" {
		conversation, turn = m.source.ConversationID, m.source.TurnID
	}
	_, err = m.tx.ExecContext(ctx, `INSERT INTO memory_entry_versions
(entry_id,version,action,actor_id,actor_name,snapshot,source_kind,conversation_id,turn_id,tool_call_id)
VALUES($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10)`, entry.ID, entry.Version, action,
		m.actor.ID, m.actor.Username, string(snapshot), m.source.Kind, conversation, turn, m.source.ToolCallID)
	if err != nil {
		return err
	}
	if m.service.audit == nil {
		return auth.ErrAuditUnavailable
	}
	labels := map[string]string{Machine: "机器记忆", Personal: "个人记忆", Environment: "环境记忆"}
	actions := map[string]string{"created": "create", "updated": "update", "deleted": "delete", "restored": "restore", "shared": "share"}
	// Ordinary audit readers may be administrators who must not see another
	// user's personal memory. Only non-content identity/version facts go here.
	return m.service.audit.AuditEventInTx(ctx, m.tx, m.actor.Username, "memory."+actions[action], fmt.Sprint(entry.ID), auth.AuditDetail{
		ActorType: "user", ActorID: m.actor.ID, ResourceType: "memory", ResourceName: labels[entry.Kind],
		Revision: entry.Version, Outcome: "succeeded", ChangeKind: action,
		ChangedFields: changedFields, Context: m.source.Kind,
	})
}

func (m *mutationTx) finish(ctx context.Context, entry Entry, changed bool, action string, fields []string) (Mutation, error) {
	result := Mutation{Entry: entry, Changed: changed}
	if changed {
		if err := m.record(ctx, entry, action, fields); err != nil {
			return Mutation{}, err
		}
	}
	if m.key != "" {
		encoded, err := json.Marshal(result)
		if err != nil {
			return Mutation{}, err
		}
		if _, err := m.tx.ExecContext(ctx, `INSERT INTO memory_mutations(actor_id,request_key,request_hash,entry_id,result)
VALUES($1,$2,$3,$4,$5::jsonb)`, m.actor.ID, m.key, m.hash, entry.ID, string(encoded)); err != nil {
			return Mutation{}, err
		}
	}
	if err := m.checkGrant(ctx, entry); err != nil {
		return Mutation{}, err
	}
	if err := m.tx.Commit(); err != nil {
		// A lost commit reply does not prove rollback. The original receipt key
		// remains the only safe way to identify this request on a later read.
		return Mutation{}, ErrOutcomeUnknown
	}
	if changed && entry.DeletedAt == nil {
		m.service.wakeEmbeddings()
	}
	return result, nil
}

func databaseError(err error) error {
	var pgerr *pgconn.PgError
	if errors.As(err, &pgerr) && pgerr.Code == "23503" {
		return ErrInvalid
	}
	return err
}

func (m *mutationTx) checkRelated(ctx context.Context, ids []idgen.ID, previous []idgen.ID) error {
	known := make(map[idgen.ID]bool, len(previous))
	for _, id := range previous {
		known[id] = true
	}
	for _, id := range ids {
		if known[id] {
			continue
		}
		var allowed bool
		if err := m.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM hosts h WHERE h.id=$1 AND h.removed_at IS NULL AND
($2 OR EXISTS(SELECT 1 FROM host_grants g WHERE g.host_id=h.id AND g.user_id=$3)))`,
			id, m.actor.Role == "admin", m.actor.ID).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrDenied
		}
	}
	return nil
}

func (m *mutationTx) setRelated(ctx context.Context, id idgen.ID, ids []idgen.ID) error {
	if _, err := m.tx.ExecContext(ctx, "DELETE FROM memory_entry_hosts WHERE entry_id=$1", id); err != nil {
		return err
	}
	for _, host := range ids {
		if _, err := m.tx.ExecContext(ctx, "INSERT INTO memory_entry_hosts(entry_id,host_id) VALUES($1,$2)", id, host); err != nil {
			return databaseError(err)
		}
	}
	return nil
}

func (s *Service) Save(ctx context.Context, actor *auth.User, input SaveInput, source Source) (Mutation, error) {
	input, err := validateSave(input)
	if err != nil {
		return Mutation{}, err
	}
	m, replay, err := s.beginMutation(ctx, actor, source, "save", input)
	if replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Mutation{}, err
	}
	defer m.tx.Rollback()
	var before Entry
	if input.ID == 0 {
		if input.Kind != Personal && m.actor.Role != "admin" {
			return Mutation{}, ErrDenied
		}
		if (input.Kind == Machine) != (input.HostID > 0) || (input.Kind == Machine && len(input.RelatedHostIDs) > 0) {
			return Mutation{}, ErrInvalid
		}
		input.ID = s.ids.NewID()
	} else {
		before, err = readEntry(ctx, m.tx, m.actor.ID, input.ID, true)
		if err != nil {
			return Mutation{}, err
		}
		if err := m.checkGrant(ctx, before); err != nil {
			return Mutation{}, err
		}
		if !before.CanWrite {
			return Mutation{}, ErrDenied
		}
		if before.Version != input.Version || before.DeletedAt != nil {
			return Mutation{}, ErrConflict
		}
		if input.Kind == "" {
			input.Kind = before.Kind
		}
		if input.HostID == 0 && before.HostID != nil {
			input.HostID = *before.HostID
		}
		if input.Kind != before.Kind || (before.HostID == nil && input.HostID != 0) ||
			(before.HostID != nil && input.HostID != *before.HostID) || (input.Kind == Machine && len(input.RelatedHostIDs) > 0) {
			return Mutation{}, ErrInvalid
		}
		if input.RelatedHostIDs == nil {
			input.RelatedHostIDs = before.RelatedHostIDs
		}
	}
	if input.RelatedHostIDs == nil {
		input.RelatedHostIDs = []idgen.ID{}
	}
	if source.Kind == "mcp" {
		target := Entry{RelatedHostIDs: input.RelatedHostIDs}
		if input.HostID > 0 {
			target.HostID = &input.HostID
		}
		if err := m.checkGrant(ctx, target); err != nil {
			return Mutation{}, err
		}
	}
	if err := m.checkRelated(ctx, input.RelatedHostIDs, before.RelatedHostIDs); err != nil {
		return Mutation{}, err
	}
	if before.ID != 0 && before.Summary == input.Content && before.Body == "" &&
		before.FactType == input.FactType && reflect.DeepEqual(before.RelatedHostIDs, input.RelatedHostIDs) {
		return m.finish(ctx, before, false, "", nil)
	}
	sourceJSON, _ := json.Marshal(source)
	action := "created"
	if before.ID == 0 {
		var host any
		if input.HostID > 0 {
			host = input.HostID
		}
		_, err = m.tx.ExecContext(ctx, `INSERT INTO memory_entries(id,kind,owner_id,host_id,summary,fact_type,source)
VALUES($1,$2,$3,$4,$5,$6,$7::jsonb)`, input.ID, input.Kind, m.actor.ID, host,
			input.Content, input.FactType, string(sourceJSON))
	} else {
		action = "updated"
		_, err = m.tx.ExecContext(ctx, `UPDATE memory_entries SET summary=$2,body='',fact_type=$3,
version=version+1,source=$4::jsonb,updated_at=clock_timestamp() WHERE id=$1`,
			input.ID, input.Content, input.FactType, string(sourceJSON))
	}
	if err != nil {
		return Mutation{}, databaseError(err)
	}
	if err := m.setRelated(ctx, input.ID, input.RelatedHostIDs); err != nil {
		return Mutation{}, err
	}
	entry, err := readEntry(ctx, m.tx, m.actor.ID, input.ID, false)
	if err != nil {
		return Mutation{}, err
	}
	return m.finish(ctx, entry, true, action, []string{"summary", "body", "fact_type", "related_hosts"})
}

func (s *Service) Delete(ctx context.Context, actor *auth.User, id idgen.ID, version idgen.Long, source Source) (Mutation, error) {
	if id <= 0 || version <= 0 {
		return Mutation{}, ErrInvalid
	}
	input := struct {
		ID      idgen.ID
		Version idgen.Long
	}{id, version}
	m, replay, err := s.beginMutation(ctx, actor, source, "delete", input)
	if replay != nil {
		return *replay, nil
	}
	if err != nil {
		return Mutation{}, err
	}
	defer m.tx.Rollback()
	entry, err := readEntry(ctx, m.tx, m.actor.ID, id, true)
	if err != nil {
		return Mutation{}, err
	}
	if err := m.checkGrant(ctx, entry); err != nil {
		return Mutation{}, err
	}
	if !entry.CanWrite {
		return Mutation{}, ErrDenied
	}
	if entry.Version != version {
		return Mutation{}, ErrConflict
	}
	if entry.DeletedAt != nil {
		return m.finish(ctx, entry, false, "", nil)
	}
	encoded, _ := json.Marshal(source)
	if _, err := m.tx.ExecContext(ctx, `UPDATE memory_entries SET deleted_at=clock_timestamp(),
updated_at=clock_timestamp(),version=version+1,source=$2::jsonb WHERE id=$1`, id, string(encoded)); err != nil {
		return Mutation{}, err
	}
	entry, err = readEntry(ctx, m.tx, m.actor.ID, id, false)
	if err != nil {
		return Mutation{}, err
	}
	return m.finish(ctx, entry, true, "deleted", []string{"deleted_at"})
}
