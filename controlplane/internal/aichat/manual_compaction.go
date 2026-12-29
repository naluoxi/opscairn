package aichat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// CompactEstimate describes the context to replay at a manual checkpoint.
type CompactEstimate struct {
	ModelID       idgen.ID   `json:"model_id"`
	ModelVersion  idgen.Long `json:"model_version"`
	ContextTokens int        `json:"context_tokens"`
}

// ManualCompactionActivity is a successful user command at a real turn boundary.
// Old checkpoints have no recorded duration.
type ManualCompactionActivity struct {
	DurationMS int `json:"duration_ms,omitempty"`
}

func (s *Service) projectManualCheckpoints(ctx context.Context, conversation idgen.ID, ids []int64, turns map[idgen.ID]*Turn) {
	// Only the newest classified manual checkpoint needs its encrypted estimate.
	// In mixed legacy conversations the envelope also identifies each unclassified
	// checkpoint. Restrict that fallback to the real turns in this history read.
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.through_turn_id,c.is_manual,c.manual_duration_ms,
		CASE WHEN c.is_manual IS NULL OR c.id=max(c.id) FILTER (WHERE c.is_manual) OVER ()
			THEN c.encrypted_summary END
		FROM ai_context_checkpoints c JOIN ai_conversations v ON v.id=c.conversation_id
		WHERE c.conversation_id=$1 AND c.through_turn_id=ANY($2::bigint[])
		AND (c.is_manual OR (c.is_manual IS NULL AND (v.compaction_usage - 'operation') <> '{}'::jsonb))
		ORDER BY c.id DESC`, conversation, ids)
	if err != nil {
		return
	}
	defer rows.Close()
	latest := true
	for rows.Next() {
		var id, through idgen.ID
		var manual sql.NullBool
		var duration sql.NullInt32
		var encrypted []byte
		if rows.Scan(&id, &through, &manual, &duration, &encrypted) != nil {
			return
		}
		var estimate *CompactEstimate
		if encrypted != nil {
			raw, err := s.vault.Open(fmt.Sprintf("ai-summary:%d", id), encrypted)
			if err == nil {
				var projection struct {
					Version  int              `json:"version"`
					Estimate *CompactEstimate `json:"manual_estimate"`
				}
				err = json.Unmarshal(raw, &projection)
				clear(raw)
				if e := projection.Estimate; err == nil && projection.Version == 3 && e != nil && e.ModelID > 0 && e.ModelVersion > 0 && e.ContextTokens > 0 {
					estimate = e
				}
			}
		}
		if !manual.Bool && estimate == nil {
			continue
		}
		turn := turns[through]
		turn.ManualCompactionActivity = &ManualCompactionActivity{DurationMS: int(duration.Int32)}
		if latest {
			turn.ManualCompaction = estimate
			latest = false
		}
	}
}

// A manual checkpoint has no user turn. Its model requests are billed separately.
type CompactResult struct {
	Compacted     bool     `json:"compacted"`
	ThroughTurnID idgen.ID `json:"through_turn_id,omitempty"`
	Usage         *Usage   `json:"usage,omitempty"`
}

// Ordinary turns hold this lock until their running row is visible. A manual
// command holds it until its checkpoint is published or the command ends.
func lockChatAdmission(ctx context.Context, tx *sql.Tx, user idgen.ID) error {
	var ok bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", fmt.Sprintf("ai-chat-admission:%d", user)).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrBusy
	}
	return nil
}

// ManualCompactionStatus is projected onto the existing turn covered by the
// command. The checkpoint supplies the estimate and the conversation owns usage.
type ManualCompactionStatus struct {
	Status    string `json:"status"`
	Compacted bool   `json:"compacted"`
	ErrorCode string `json:"error_code,omitempty"`
}

type CompactAdmission struct {
	ManualCompactionStatus
	ThroughTurnID idgen.ID `json:"through_turn_id,omitempty"`
}

type compactRecord struct {
	CompactAdmission
	OperationID idgen.ID `json:"operation_id"`
}

func (s *Service) manualCompactRecord(ctx context.Context, user, conversation idgen.ID) (compactRecord, error) {
	var missing idgen.ID
	for {
		var raw []byte
		err := s.db.QueryRowContext(ctx, `SELECT COALESCE(compaction_usage->'operation','{}'::jsonb)
			FROM ai_conversations WHERE id=$1 AND user_id=$2`, conversation, user).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return compactRecord{}, authz.ErrNotFound
		}
		if err != nil {
			return compactRecord{}, err
		}
		var state compactRecord
		if err := json.Unmarshal(raw, &state); err != nil || state.Status != "running" {
			return state, err
		}
		if state.OperationID <= 0 {
			return compactRecord{}, ErrIncomplete
		}
		s.mu.Lock()
		cmd := s.compactions[conversation]
		s.mu.Unlock()
		if cmd != nil && cmd.id == state.OperationID {
			return state, nil
		}
		// A worker may have finished between the SQL read and the lookup.
		// If its terminal write failed, don't leave observers waiting forever.
		if missing != 0 {
			if state.OperationID == missing {
				state.Status, state.ErrorCode = "failed", "compaction_interrupted"
			}
			return state, nil
		}
		missing = state.OperationID
	}
}

// Observers wait on ready for admission or on done for the legacy synchronous
// response. Closing either browser request leaves the admitted worker alone.
type compactCommand struct {
	id           idgen.ID
	ready        chan struct{}
	done         chan struct{}
	observers    atomic.Int32
	start        compactRecord
	admissionErr error
	result       CompactResult
	err          error
	cancel       context.CancelFunc
}

func (s *Service) BeginCompact(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) (CompactAdmission, error) {
	cmd, err := s.startCompact(ctx, actor, token, conversation, true)
	if err != nil {
		return CompactAdmission{}, err
	}
	return cmd.start.CompactAdmission, nil
}

func (s *Service) Compact(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) (CompactResult, error) {
	cmd, err := s.startCompact(ctx, actor, token, conversation, false)
	if err != nil {
		return CompactResult{}, err
	}
	select {
	case <-cmd.done:
		return cmd.result, cmd.err
	case <-ctx.Done():
		return CompactResult{}, ctx.Err()
	}
}

func (s *Service) startCompact(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, join bool) (*compactCommand, error) {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return nil, err
	}
	if err := s.messageSession(ctx, actor, token); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if existing := s.compactions[conversation]; existing != nil {
		s.mu.Unlock()
		if !join {
			return nil, ErrBusy
		}
		select {
		case <-existing.ready:
			return existing, existing.admissionErr
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.closed {
		s.mu.Unlock()
		return nil, ErrUnavailable
	}
	select {
	case s.slots <- struct{}{}:
	default:
		s.mu.Unlock()
		return nil, ErrBusy
	}
	runCtx, cancel := context.WithTimeout(s.backgroundCtx, 30*time.Minute)
	cmd := &compactCommand{id: s.ids.NewID(), ready: make(chan struct{}), done: make(chan struct{}), cancel: cancel}
	s.compactions[conversation] = cmd
	s.backgroundWG.Add(1)
	s.mu.Unlock()

	r := &Run{service: s, ctx: runCtx, cancel: cancel, actor: actor, token: token, conversation: conversation, manualCompact: true,
		turn: Turn{ID: cmd.id, CreatedAt: time.Now(), Source: "user"}}
	// The request context gates admission. The advisory transaction and any
	// admitted provider request belong to the runtime.
	guard, err := s.db.BeginTx(runCtx, nil)
	var checkpoint contextCheckpoint
	if err == nil {
		checkpoint, cmd.start, err = r.admitCompact(ctx, guard)
	}
	cmd.admissionErr = err
	close(cmd.ready)
	finish := func() {
		if guard != nil {
			_ = guard.Rollback()
		}
		cancel()
		s.mu.Lock()
		delete(s.compactions, conversation)
		<-s.slots
		close(cmd.done)
		s.mu.Unlock()
		s.backgroundWG.Done()
	}
	if err != nil || cmd.start.Status != "running" {
		cmd.result = CompactResult{ThroughTurnID: cmd.start.ThroughTurnID}
		finish()
		return cmd, err
	}
	go func() {
		defer finish()
		cmd.result, cmd.err = r.runManualCompact(guard, checkpoint)
		if cmd.err != nil {
			if stopped := r.ctx.Err(); stopped != nil {
				cmd.err = stopped
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			failed := cmd.start
			failed.Status, failed.ErrorCode = "failed", compactErrorCode(cmd.err)
			raw, _ := json.Marshal(failed)
			// An ambiguous commit may already have published completed atomically
			// with its checkpoint. Never overwrite that result or a newer command.
			_, err := s.db.ExecContext(ctx, `UPDATE ai_conversations SET compaction_usage=jsonb_set(compaction_usage,'{operation}',$3::jsonb)
				WHERE id=$1 AND compaction_usage->'operation'->>'operation_id'=$2
				AND compaction_usage->'operation'->>'status'='running'`, conversation, fmt.Sprint(cmd.start.OperationID), string(raw))
			if err != nil {
				cmd.err = err
			}
		}
	}()
	return cmd, nil
}

func (r *Run) admitCompact(ctx context.Context, guard *sql.Tx) (contextCheckpoint, compactRecord, error) {
	var checkpoint contextCheckpoint
	var state compactRecord
	if err := lockChatAdmission(ctx, guard, r.actor.ID); err != nil {
		return checkpoint, state, err
	}
	var busy bool
	var latest idgen.ID
	err := guard.QueryRowContext(ctx, `SELECT c.model_id,c.model_version,c.tool_version,c.reasoning,c.thinking_budget,c.execution_mode,
		EXISTS(SELECT 1 FROM ai_turns WHERE user_id=$2 AND status='running')
		OR EXISTS(SELECT 1 FROM ai_user_messages WHERE conversation_id=$1 AND mode='queue' AND status='pending'),
		(SELECT COALESCE(max(id),0) FROM ai_turns WHERE conversation_id=$1 AND status<>'running')
		FROM ai_conversations c WHERE c.id=$1 AND c.user_id=$2 AND NOT c.archived`, r.conversation, r.actor.ID).Scan(
		&r.model.ID, &r.model.Version, &r.toolVersion, &r.model.Reasoning, &r.model.ThinkingBudget, &r.turn.ExecutionMode, &busy, &latest)
	if errors.Is(err, sql.ErrNoRows) {
		return checkpoint, state, authz.ErrNotFound
	}
	if err != nil {
		return checkpoint, state, err
	}
	if busy {
		return checkpoint, state, ErrBusy
	}
	checkpoint, err = r.service.checkpoint(ctx, r.conversation)
	if err != nil {
		return checkpoint, state, err
	}
	r.summaryThrough = checkpoint.Through
	state.OperationID, state.ThroughTurnID, state.Status = r.turn.ID, latest, "running"
	if latest <= checkpoint.Through {
		state.Status = "completed"
		return checkpoint, state, nil
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return checkpoint, state, err
	}
	if err := ctx.Err(); err != nil {
		return checkpoint, state, err
	}
	var accepted idgen.ID
	err = r.service.db.QueryRowContext(r.ctx, `UPDATE ai_conversations SET compaction_usage=jsonb_set(compaction_usage,'{operation}',$3::jsonb)
		WHERE id=$1 AND user_id=$2 AND NOT archived RETURNING id`, r.conversation, r.actor.ID, string(raw)).Scan(&accepted)
	if errors.Is(err, sql.ErrNoRows) {
		err = authz.ErrNotFound
	} else if err != nil {
		// A lost database reply may follow a successful admission. Read back
		// this exact ID before deciding whether a worker still needs to run.
		check, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		saved, checkErr := r.service.manualCompactRecord(check, r.actor.ID, r.conversation)
		if checkErr == nil && saved.OperationID == state.OperationID {
			return checkpoint, saved, nil
		}
	}
	return checkpoint, state, err
}

func compactErrorCode(err error) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "compaction_interrupted"
	case errors.Is(err, ErrRemote):
		return "model_request_failed"
	case errors.Is(err, ErrIncomplete):
		return "model_response_incomplete"
	case errors.Is(err, ErrLimit):
		return "ai_limit_exceeded"
	case errors.Is(err, ErrChanged):
		return "configuration_changed"
	case errors.Is(err, authz.ErrDenied):
		return "access_denied"
	case errors.Is(err, outboundproxy.ErrRoute):
		return "model_proxy_failed"
	case errors.Is(err, ErrInvalid):
		return "invalid_arguments"
	default:
		return "internal_error"
	}
}

func (r *Run) runManualCompact(guard *sql.Tx, checkpoint contextCheckpoint) (CompactResult, error) {
	var result CompactResult
	s, ctx := r.service, r.ctx
	modelID, version := r.model.ID, r.model.Version
	reasoning, budget := r.model.Reasoning, r.model.ThinkingBudget
	conversation := r.conversation
	model, key, err := s.scanModel(guard.QueryRowContext(ctx, "SELECT "+modelColumns+" FROM ai_models WHERE id=$1", modelID), true)
	if err != nil {
		return result, err
	}
	if !model.Enabled || model.Version != version {
		return result, ErrChanged
	}
	model.Reasoning, model.ThinkingBudget = reasoning, budget
	if err := validateSession(model); err != nil {
		return result, err
	}
	raw, err := s.vault.Open(fmt.Sprintf("ai-model:%d", model.ID), key)
	if err != nil {
		return result, err
	}
	model.key = string(raw)
	clear(raw)
	model.SystemPrompt = conversationSystemPrompt(model.SystemPrompt, r.toolVersion, r.turn.Source) + "\n\n" + historyCheckpointInstructions
	r.model = model
	go r.watch()
	history, err := s.loadTurns(ctx, guard, conversation, true, checkpoint)
	if err != nil {
		return result, err
	}
	r.history, err = s.prepareHistory(ctx, guard, model, history, checkpoint, false)
	if err != nil {
		return result, err
	}
	options := r.initialOptions()
	r.applyWorkspacePrompt(options)
	options.personalMemory, err = r.personalMemorySnapshot(false)
	if err != nil {
		return result, err
	}
	ignore := func(Event) error { return nil }
	if err := r.prepareWeb(&options, ignore); err != nil {
		return result, err
	}
	var total providerResult
	if err := r.compact(&options, &total, ignore); err != nil {
		return result, err
	}
	return CompactResult{Compacted: true, ThroughTurnID: r.summaryThrough, Usage: &total.usage}, nil
}
