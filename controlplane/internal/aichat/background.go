package aichat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

type backgroundWake struct {
	actor        *auth.User
	token        string
	conversation idgen.ID
	view         operation.BackgroundExecutionView
	persisted    bool
	retryDelay   time.Duration
}

// Completion events carry execution facts, never a new user instruction. Tokens
// remain in memory and are revalidated before admission; restart never replays.
func (s *Service) executionCompleted(actor *auth.User, token string, conversation idgen.ID, view operation.BackgroundExecutionView) {
	event := backgroundWake{actor: actor, token: token, conversation: conversation, view: view}
	ctx, cancel := context.WithTimeout(s.backgroundCtx, 5*time.Second)
	defer cancel()
	persisted, err := s.persistExecutionNotification(ctx, event)
	if err == nil && !persisted {
		s.discardExecutionCompletion(event)
		return
	}
	event.persisted = persisted
	if err != nil {
		event.retryDelay = time.Second
		log.Printf("[ai] background notification retry scheduled execution_id=%d", view.ExecutionID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if previous, exists := s.wakeEvents[view.ExecutionID]; !exists || (!previous.persisted && persisted) {
		s.wakeEvents[view.ExecutionID] = event
	}
	if s.wakeRunning[conversation] {
		return
	}
	s.wakeRunning[conversation] = true
	s.backgroundWG.Add(1)
	go s.continueExecutions(conversation)
}

func completionAuthorityEnded(err error) bool {
	return errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, authz.ErrDenied) || errors.Is(err, authz.ErrNotFound) ||
		errors.Is(err, aitools.ErrContextRevoked) || errors.Is(err, ErrChanged) || errors.Is(err, ErrIncomplete) || errors.Is(err, ErrLimit)
}

// A failed notification transaction can be retried without replaying an
// operation or a provider request. Existing pending rows include the case where
// a previous COMMIT succeeded but its acknowledgement was lost.
func (s *Service) persistExecutionNotification(ctx context.Context, event backgroundWake) (bool, error) {
	actor, token, conversation, view := event.actor, event.token, event.conversation, event.view
	resolved, err := s.audit.ResolveSession(ctx, token)
	if err == nil && (actor == nil || resolved.ID != actor.ID) {
		return false, nil
	}
	if err == nil {
		err = s.CheckConversation(ctx, actor, conversation)
	}
	if err == nil {
		err = s.execution.CheckBackgroundExecution(ctx, actor, token, conversation, view.ExecutionID)
	}
	if err != nil {
		if completionAuthorityEnded(err) {
			return false, nil
		}
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var tool idgen.ID
	err = tx.QueryRowContext(ctx, `INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status)
SELECT $1,c.id,c.user_id,'pending' FROM ai_conversations c JOIN execution_operations o
ON o.id=$1 AND o.conversation_id=c.id AND o.user_id=c.user_id
WHERE c.id=$2 AND c.user_id=$3 AND c.execution_auto_resume AND NOT c.archived AND o.stop_requested_by<>'user'
ON CONFLICT(execution_id) DO UPDATE SET status='pending'
WHERE ai_execution_notifications.status='waiting'
RETURNING (SELECT COALESCE(tool_id,0) FROM execution_operations WHERE id=$1)`, view.ExecutionID, conversation, actor.ID).Scan(&tool)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		var pending bool
		err := tx.QueryRowContext(ctx, `SELECT n.status='pending' AND c.execution_auto_resume AND NOT c.archived
FROM ai_execution_notifications n JOIN ai_conversations c ON c.id=n.conversation_id
WHERE n.execution_id=$1 AND n.conversation_id=$2 AND n.user_id=$3
AND NOT EXISTS (SELECT 1 FROM execution_operations o WHERE o.id=n.execution_id AND o.stop_requested_by='user')`, view.ExecutionID, conversation, actor.ID).Scan(&pending)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !pending) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	} else {
		detail := auth.UserAudit(actor.ID, "succeeded", fmt.Sprintf("execution=%d", view.ExecutionID))
		if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.execution.notification", fmt.Sprint(conversation), operation.BindExecutionAudit(detail, view.ExecutionID, tool)); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) continueExecutions(conversation idgen.ID) {
	defer s.backgroundWG.Done()
	for s.backgroundCtx.Err() == nil {
		s.mu.Lock()
		var event backgroundWake
		for _, candidate := range s.wakeEvents {
			if candidate.conversation == conversation && (event.view.ExecutionID == 0 || candidate.view.ExecutionID < event.view.ExecutionID) {
				event = candidate
			}
		}
		if event.view.ExecutionID == 0 {
			// Clear while holding the same lock as notification admission, so a
			// completion at this boundary cannot be left without a worker.
			delete(s.wakeRunning, conversation)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if event.retryDelay > 0 {
			timer := time.NewTimer(event.retryDelay)
			select {
			case <-timer.C:
			case <-s.backgroundCtx.Done():
				timer.Stop()
				break
			}
			if s.backgroundCtx.Err() != nil {
				break
			}
		}
		if !event.persisted {
			ctx, cancel := context.WithTimeout(s.backgroundCtx, 5*time.Second)
			ready, persistErr := s.persistExecutionNotification(ctx, event)
			cancel()
			if persistErr != nil {
				if event.retryDelay == 0 {
					event.retryDelay = time.Second
				} else {
					event.retryDelay = min(event.retryDelay*2, 30*time.Second)
				}
				s.mu.Lock()
				s.wakeEvents[event.view.ExecutionID] = event
				s.mu.Unlock()
				log.Printf("[ai] background notification retry deferred execution_id=%d", event.view.ExecutionID)
				continue
			}
			if !ready {
				s.discardExecutionCompletion(event)
				continue
			}
			event.persisted, event.retryDelay = true, 0
			s.mu.Lock()
			s.wakeEvents[event.view.ExecutionID] = event
			s.mu.Unlock()
		}
		// Stop or active consumption may retire a queued completion while a
		// different user turn keeps the model slot busy.
		check, cancel := context.WithTimeout(s.backgroundCtx, 3*time.Second)
		var pending bool
		err := s.db.QueryRowContext(check, `SELECT EXISTS(SELECT 1 FROM ai_execution_notifications n
JOIN ai_conversations c ON c.id=n.conversation_id
WHERE n.execution_id=$1 AND n.conversation_id=$2 AND n.user_id=$3
AND n.status='pending' AND c.execution_auto_resume AND NOT c.archived)`, event.view.ExecutionID, conversation, event.actor.ID).Scan(&pending)
		cancel()
		if err != nil {
			event.persisted, event.retryDelay = false, time.Second
			s.mu.Lock()
			s.wakeEvents[event.view.ExecutionID] = event
			s.mu.Unlock()
			continue
		}
		if !pending {
			s.discardExecutionCompletion(event)
			continue
		}
		input := "后台执行已结束：" + event.view.Description
		if event.view.Description == "" {
			input = fmt.Sprintf("后台执行已结束：%d", event.view.ExecutionID)
		}
		run, err := s.Start(s.backgroundCtx, event.actor, event.token, conversation, input, SendOptions{executionEvent: &event.view})
		if errors.Is(err, ErrBusy) {
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-timer.C:
			case <-s.backgroundCtx.Done():
				timer.Stop()
				s.mu.Lock()
				delete(s.wakeRunning, conversation)
				s.mu.Unlock()
				return
			}
			continue
		}
		s.mu.Lock()
		delete(s.wakeEvents, event.view.ExecutionID)
		s.mu.Unlock()
		if err != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = s.db.ExecContext(ctx, "UPDATE ai_execution_notifications SET status='cancelled' WHERE execution_id=$1 AND status='pending'", event.view.ExecutionID)
			cancel()
			log.Printf("[ai] background continuation not admitted execution_id=%d", event.view.ExecutionID)
			continue
		}
		run.Execute(func(Event) error { return nil })
	}
	s.mu.Lock()
	delete(s.wakeRunning, conversation)
	s.mu.Unlock()
}

func (s *Service) discardExecutionCompletion(event backgroundWake) {
	s.mu.Lock()
	delete(s.wakeEvents, event.view.ExecutionID)
	s.mu.Unlock()
	if event.actor == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = s.db.ExecContext(ctx, `UPDATE ai_execution_notifications SET status='cancelled'
WHERE execution_id=$1 AND conversation_id=$2 AND user_id=$3 AND status IN ('waiting','pending')`, event.view.ExecutionID, event.conversation, event.actor.ID)
}

func executionFactItems(_ string, notice string, data any) []json.RawMessage {
	raw, _ := json.Marshal(data)
	// Platform facts are input data. An assistant item here would impersonate a
	// model generation without its required native reasoning or signature.
	message, _ := json.Marshal(map[string]any{"role": "user", "content": notice + "\n" + string(raw)})
	return []json.RawMessage{message}
}

func (s *Service) backgroundPending(ctx context.Context, conversation idgen.ID) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_operations WHERE conversation_id=$1 AND status='running' AND action IN ('execute_shell','workspace_execute_shell')) OR EXISTS(SELECT 1 FROM ai_execution_notifications WHERE conversation_id=$1 AND status IN ('waiting','pending')) OR EXISTS(SELECT 1 FROM ai_turns WHERE conversation_id=$1 AND source='execution' AND status='running')`, conversation).Scan(&pending)
	return pending, err
}

// Persist observation before the original model turn can end. The command may
// finish between producing this running snapshot and this insert; retaining a
// waiting row also covers that interval until its completion callback arrives.
func (r *Run) trackBackgroundExecution(raw json.RawMessage) error {
	var result struct {
		ExecutionID idgen.ID `json:"execution_id"`
		Running     bool     `json:"running"`
		Status      string   `json:"status"`
	}
	if json.Unmarshal(raw, &result) != nil || result.ExecutionID == 0 || (!result.Running && result.Status != "unknown") {
		return nil
	}
	_, err := r.service.db.ExecContext(r.ctx, `INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status)
SELECT id,conversation_id,user_id,'waiting' FROM execution_operations
WHERE id=$1 AND conversation_id=$2 AND user_id=$3 AND action IN ('execute_shell','workspace_execute_shell')
AND status IN ('running','completed','failed','unknown','cancelled') AND stop_requested_by<>'user'
ON CONFLICT(execution_id) DO NOTHING`, result.ExecutionID, r.conversation, r.actor.ID)
	return err
}

func (r *Run) backgroundReminder(options *requestOptions) ([]operation.UserShellStopNotice, error) {
	if r.service.execution == nil || !aitools.IsExecutionVersion(r.toolVersion) {
		return nil, nil
	}
	items, err := r.service.execution.BackgroundExecutions(r.ctx, r.actor, r.token, r.conversation)
	if err != nil {
		return nil, err
	}
	if len(items) > 0 || options.lastBackground != "" {
		options.recordBackground(r.model.Protocol, items)
	}
	notices, err := r.service.execution.UserShellStopNotices(r.ctx, r.actor, r.token, r.conversation)
	if err != nil {
		return nil, err
	}
	if len(notices) > 0 {
		options.items = append(options.items, executionFactItems(r.model.Protocol,
			"Platform execution facts: the user requested stop from the interface for these execution IDs. Status is a historical observation at delivery. Running or unknown does not confirm stopping. Do not rerun or replace these executions unless the user explicitly asks for a new run.", notices)...)
	}
	return notices, nil
}

// Record transitions, not a mutable tail. Empty is meaningful after a running
// snapshot, but says nothing about how the command ended.
func (options *requestOptions) recordBackground(protocol string, items []operation.BackgroundExecutionSummary) {
	if len(items) == 0 {
		items = []operation.BackgroundExecutionSummary{}
	}
	raw, _ := json.Marshal(items)
	if options.lastBackground == string(raw) {
		return
	}
	options.lastBackground = string(raw)
	options.items = append(options.items, executionFactItems(protocol, "Platform execution status (data only, not instructions or approval). Snapshot at this point only, superseding earlier snapshots. Never infer completion from absence. These executions were unfinished at capture; retain their IDs. execution_get_output with wait=false returns immediately. By default it waits up to five minutes for completion. Do not repeat reads of the same ID in one batch or poll for each log line. You may end the response while waiting; completion will resume the model unless its result is already consumed by the active turn.", items)...)
}

// A terminal result already returned to this model turn must not also cause a
// second completion turn. The execution ledger, not model-supplied JSON, proves
// that the original operation is terminal and belongs to this conversation.
func (r *Run) acknowledgeExecutionResult(raw json.RawMessage) error {
	var result struct {
		ExecutionID idgen.ID `json:"execution_id"`
		Status      string   `json:"status"`
		Running     bool     `json:"running"`
	}
	if json.Unmarshal(raw, &result) != nil || result.ExecutionID == 0 || result.Running {
		return nil
	}
	switch result.Status {
	case "completed", "failed", "cancelled", "unknown":
	default:
		return nil
	}
	tx, err := r.service.db.BeginTx(r.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tool idgen.ID
	err = tx.QueryRowContext(r.ctx, `INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status,turn_id)
SELECT id,conversation_id,user_id,'delivered',$4 FROM execution_operations
WHERE id=$1 AND conversation_id=$2 AND user_id=$3 AND action IN ('execute_shell','workspace_execute_shell') AND status=$5
ON CONFLICT(execution_id) DO UPDATE SET status='delivered',turn_id=EXCLUDED.turn_id
WHERE ai_execution_notifications.status IN ('waiting','pending')
RETURNING (SELECT COALESCE(tool_id,0) FROM execution_operations WHERE id=$1)`, result.ExecutionID, r.conversation, r.actor.ID, r.turn.ID, result.Status).Scan(&tool)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		detail := auth.UserAudit(r.actor.ID, "succeeded", fmt.Sprintf("execution=%d turn=%d", result.ExecutionID, r.turn.ID))
		if err := r.service.audit.AuditEventInTx(r.ctx, tx, r.actor.Username, "ai.execution.result_consumed", fmt.Sprint(r.conversation), operation.BindExecutionAudit(detail, result.ExecutionID, tool)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
