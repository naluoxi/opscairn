package aichat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const userMessageColumns = `id,target_turn_id,COALESCE(applied_turn_id,0),mode,content,status,created_at,included_at,error,workspace_references`

func scanUserMessage(row scanner, tail ...any) (UserMessage, error) {
	var message UserMessage
	var references []byte
	fields := []any{&message.ID, &message.TargetTurnID, &message.AppliedTurnID, &message.Mode,
		&message.Content, &message.Status, &message.CreatedAt, &message.IncludedAt, &message.Error, &references}
	if err := row.Scan(append(fields, tail...)...); err != nil {
		return message, err
	}
	return message, json.Unmarshal(references, &message.References)
}

func validMessageInput(in MessageInput) bool {
	if in.TargetTurnID <= 0 || (in.Mode != "steer" && in.Mode != "queue") || !validWorkspaceInput(in.Content, in.References, false) || len(in.RequestID) == 0 || len(in.RequestID) > 128 {
		return false
	}
	for _, c := range in.RequestID {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("-_.:", c)) {
			return false
		}
	}
	return true
}

func messageHash(conversation idgen.ID, in MessageInput) string {
	raw, _ := json.Marshal(struct {
		Conversation idgen.ID
		Input        MessageInput
	}{conversation, in})
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (s *Service) messageSession(ctx context.Context, actor *auth.User, token string) error {
	current, err := s.audit.ResolveSession(ctx, token)
	if err != nil || current.ID != actor.ID {
		return authz.ErrDenied
	}
	return nil
}

func (s *Service) priorUserMessage(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, user idgen.ID, requestID, hash string) (UserMessage, error) {
	var storedHash string
	message, err := scanUserMessage(query.QueryRowContext(ctx,
		"SELECT "+userMessageColumns+",request_hash FROM ai_user_messages WHERE user_id=$1 AND request_id=$2", user, requestID), &storedHash)
	if err == nil && hash != storedHash {
		return UserMessage{}, ErrMessageConflict
	}
	return message, err
}

// SubmitMessage preserves a real user's extra input before acknowledging it.
// The conversation row serializes admission, final-response sealing and Stop.
func (s *Service) SubmitMessage(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, in MessageInput) (UserMessage, error) {
	if !validMessageInput(in) {
		return UserMessage{}, ErrInvalid
	}
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return UserMessage{}, err
	}
	if err := s.messageSession(ctx, actor, token); err != nil {
		return UserMessage{}, err
	}
	hash := messageHash(conversation, in)
	if previous, err := s.priorUserMessage(ctx, s.db, actor.ID, in.RequestID, hash); !errors.Is(err, sql.ErrNoRows) {
		return previous, err
	}
	if err := s.checkWorkspaceReferences(ctx, actor, in.References); err != nil {
		return UserMessage{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return UserMessage{}, err
	}
	defer tx.Rollback()
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT enabled FROM users WHERE id=$1 FOR SHARE", actor.ID).Scan(&enabled); err != nil {
		return UserMessage{}, err
	}
	if !enabled {
		return UserMessage{}, authz.ErrDenied
	}
	var allowed bool
	var mode operation.Mode
	var version idgen.Long
	if err := tx.QueryRowContext(ctx, "SELECT execution_auto_resume AND NOT archived,execution_mode,execution_policy_version FROM ai_conversations WHERE id=$1 AND user_id=$2 FOR UPDATE", conversation, actor.ID).Scan(&allowed, &mode, &version); err != nil {
		return UserMessage{}, authz.ErrNotFound
	}
	if previous, err := s.priorUserMessage(ctx, tx, actor.ID, in.RequestID, hash); !errors.Is(err, sql.ErrNoRows) {
		return previous, err
	}
	if in.Mode == "queue" && in.ExpectedModeVersion != nil && *in.ExpectedModeVersion != version {
		return UserMessage{}, operation.ErrModeChanged
	}
	var accepting bool
	if err := tx.QueryRowContext(ctx, "SELECT status='running' AND accepting_inputs FROM ai_turns WHERE id=$1 AND conversation_id=$2 AND user_id=$3", in.TargetTurnID, conversation, actor.ID).Scan(&accepting); err != nil || !accepting || !allowed {
		return UserMessage{}, ErrMessageStale
	}
	if err := s.messageSession(ctx, actor, token); err != nil {
		return UserMessage{}, err
	}
	var pending, total int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FILTER(WHERE status='pending'),count(*) FROM ai_user_messages WHERE conversation_id=$1", conversation).Scan(&pending, &total); err != nil {
		return UserMessage{}, err
	}
	if pending >= 32 || total >= 200 {
		return UserMessage{}, ErrLimit
	}
	id := s.ids.NewID()
	message, err := scanUserMessage(tx.QueryRowContext(ctx, "INSERT INTO ai_user_messages(id,conversation_id,user_id,session_hash,request_id,request_hash,target_turn_id,mode,content,queued_execution_mode,queued_execution_mode_version,workspace_references) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,CASE WHEN $8='queue' THEN $10::text END,CASE WHEN $8='queue' THEN $11::bigint END,$12) RETURNING "+userMessageColumns,
		id, conversation, actor.ID, secrets.Hash(token), in.RequestID, hash, in.TargetTurnID, in.Mode, in.Content, mode, version, workspaceReferencesJSON(in.References)))
	if err != nil {
		var state interface{ SQLState() string }
		if errors.As(err, &state) && state.SQLState() == "23505" {
			tx.Rollback()
			return s.priorUserMessage(ctx, s.db, actor.ID, in.RequestID, hash)
		}
		return UserMessage{}, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.message.receive", fmt.Sprint(conversation), auth.UserAudit(actor.ID, "succeeded", fmt.Sprintf("message=%d mode=%s target_turn=%d", id, in.Mode, in.TargetTurnID))); err != nil {
		return UserMessage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return UserMessage{}, ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		// Retrying the same key recovers the one receipt; no new worker is
		// created on an unconfirmed admission.
		return UserMessage{}, ErrMessageOutcomeUnknown
	}
	s.messageSessions[message.ID] = messageContinuation{actor: actor, token: token, conversation: conversation, mode: in.Mode, targetTurn: in.TargetTurnID}
	return message, nil
}

func (s *Service) Messages(ctx context.Context, actor *auth.User, conversation idgen.ID) ([]UserMessage, error) {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return nil, err
	}
	return s.loadUserMessages(ctx, s.db, "conversation_id=$1", conversation)
}

func (s *Service) loadUserMessages(ctx context.Context, query turnQuerier, where string, args ...any) ([]UserMessage, error) {
	rows, err := query.QueryContext(ctx, "SELECT "+userMessageColumns+" FROM ai_user_messages WHERE "+where+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []UserMessage{}
	for rows.Next() {
		message, err := scanUserMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}

func (s *Service) CancelMessage(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) error {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return err
	}
	if err := s.messageSession(ctx, actor, token); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked idgen.ID
	if err := tx.QueryRowContext(ctx, "SELECT id FROM ai_conversations WHERE id=$1 AND user_id=$2 FOR UPDATE", conversation, actor.ID).Scan(&locked); err != nil {
		return authz.ErrNotFound
	}
	if err := s.messageSession(ctx, actor, token); err != nil {
		return err
	}
	var status string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM ai_user_messages WHERE id=$1 AND conversation_id=$2 AND user_id=$3 FOR UPDATE", id, conversation, actor.ID).Scan(&status); err != nil {
		return authz.ErrNotFound
	}
	if status == "cancelled" {
		return nil
	}
	if status != "pending" {
		return ErrMessageConflict
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_user_messages SET status='cancelled',error='已取消，未纳入上下文' WHERE id=$1", id); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.message.cancel", fmt.Sprint(conversation), auth.UserAudit(actor.ID, "succeeded", fmt.Sprintf("message=%d", id))); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return ErrMessageOutcomeUnknown
	}
	s.mu.Lock()
	delete(s.messageSessions, id)
	s.mu.Unlock()
	return nil
}

// includeSteering consumes a complete, ordered group only between provider/tool
// batches. A terminal response closes admission under the same database lock.
func (r *Run) includeSteering(options *requestOptions, emit func(Event) error, terminal bool) (bool, error) {
	s := r.service
	if err := r.authorized(r.ctx); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(r.ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var allowed bool
	if err := tx.QueryRowContext(r.ctx, "SELECT execution_auto_resume AND NOT archived FROM ai_conversations WHERE id=$1 FOR UPDATE", r.conversation).Scan(&allowed); err != nil {
		return false, err
	}
	if !allowed {
		return false, context.Canceled
	}
	messages, err := s.loadUserMessages(r.ctx, tx, "target_turn_id=$1 AND mode='steer' AND status='pending'", r.turn.ID)
	if err != nil {
		return false, err
	}
	included := make([]UserMessage, 0, len(messages))
	for _, message := range messages {
		var valid bool
		if err := tx.QueryRowContext(r.ctx, `SELECT EXISTS(SELECT 1 FROM ai_user_messages m JOIN sessions s ON s.id=m.session_hash
JOIN users u ON u.id=m.user_id WHERE m.id=$1 AND s.user_id=m.user_id AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp() AND u.enabled)`, message.ID).Scan(&valid); err != nil {
			return false, err
		}
		if !valid {
			if _, err := tx.ExecContext(r.ctx, "UPDATE ai_user_messages SET status='interrupted',error='原登录已失效，未纳入上下文' WHERE id=$1", message.ID); err != nil {
				return false, err
			}
			continue
		}
		saved, err := scanUserMessage(tx.QueryRowContext(r.ctx, "UPDATE ai_user_messages SET status='included',applied_turn_id=$2,included_at=clock_timestamp() WHERE id=$1 RETURNING "+userMessageColumns, message.ID, r.turn.ID))
		if err != nil {
			return false, err
		}
		included = append(included, saved)
	}
	if terminal && len(included) == 0 {
		if _, err := tx.ExecContext(r.ctx, "UPDATE ai_turns SET accepting_inputs=false WHERE id=$1 AND status='running'", r.turn.ID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, ErrMessageOutcomeUnknown
	}
	for _, message := range included {
		r.steeringThrough = message.ID
		r.turn.UserMessages = append(r.turn.UserMessages, message)
		options.items = append(options.items, userMessageItem(message))
		copy := message
		if err := emit(Event{Type: "user_message", Message: &copy}); err != nil {
			return false, err
		}
	}
	s.mu.Lock()
	for _, message := range messages {
		delete(s.messageSessions, message.ID)
	}
	s.mu.Unlock()
	return len(included) > 0, nil
}

func userMessageItem(message UserMessage) json.RawMessage {
	// Keep the authenticated user role. References are encoded separately
	// so provider formatting never becomes stored conversation text.
	if len(message.References) > 0 {
		raw, _ := json.Marshal(workspaceUserItem{Input: &workspaceUserInput{Content: message.Content, References: message.References}})
		return raw
	}
	raw, _ := json.Marshal(map[string]any{"role": "user", "content": message.Content})
	return raw
}

type messageContinuation struct {
	actor        *auth.User
	token        string
	conversation idgen.ID
	mode         string
	targetTurn   idgen.ID
}

func (s *Service) startMessageContinuation(conversation idgen.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.messageWorkers[conversation] {
		return
	}
	s.messageWorkers[conversation] = true
	s.backgroundWG.Add(1)
	go s.continueMessages(conversation)
}

func (s *Service) continueMessages(conversation idgen.ID) {
	defer s.backgroundWG.Done()
	registered := true
	defer func() {
		if !registered {
			return
		}
		s.mu.Lock()
		delete(s.messageWorkers, conversation)
		s.mu.Unlock()
	}()
	for s.backgroundCtx.Err() == nil {
		ctx, cancel := context.WithTimeout(s.backgroundCtx, 5*time.Second)
		message, err := scanUserMessage(s.db.QueryRowContext(ctx, "SELECT "+userMessageColumns+" FROM ai_user_messages WHERE conversation_id=$1 AND mode='queue' AND status='pending' ORDER BY id LIMIT 1", conversation))
		cancel()
		if errors.Is(err, sql.ErrNoRows) {
			// Admission remembers the session while holding this same mutex
			// across commit. A just-committed queue must not lose its worker.
			s.mu.Lock()
			pending := false
			for _, item := range s.messageSessions {
				pending = pending || item.conversation == conversation && item.mode == "queue"
			}
			if !pending {
				delete(s.messageWorkers, conversation)
				registered = false
			}
			s.mu.Unlock()
			if pending {
				continue
			}
			return
		}
		if err != nil {
			if !s.waitMessageRetry() {
				return
			}
			continue
		}
		s.mu.Lock()
		continuation, exists := s.messageSessions[message.ID]
		s.mu.Unlock()
		if !exists {
			s.interruptMessage(message.ID, "原运行上下文已失效，未自动发送")
			continue
		}
		if err := s.CheckConversation(s.backgroundCtx, continuation.actor, conversation); err != nil {
			s.interruptMessages(conversation, message.TargetTurnID, "原运行或授权已变化，未自动发送")
			continue
		}
		if err := s.messageSession(s.backgroundCtx, continuation.actor, continuation.token); err != nil {
			s.interruptMessage(message.ID, "原登录已失效，未自动发送")
			continue
		}
		run, err := s.Start(s.backgroundCtx, continuation.actor, continuation.token, conversation, message.Content, SendOptions{queuedMessage: &message})
		if errors.Is(err, ErrBusy) {
			if !s.waitMessageRetry() {
				return
			}
			continue
		}
		s.mu.Lock()
		delete(s.messageSessions, message.ID)
		s.mu.Unlock()
		if err != nil {
			if errors.Is(err, ErrMessageStale) && s.messageCancelled(message.ID) {
				continue
			}
			if errors.Is(err, authz.ErrDenied) && s.CheckConversation(s.backgroundCtx, continuation.actor, conversation) == nil && s.messageSession(s.backgroundCtx, continuation.actor, continuation.token) != nil {
				s.interruptMessage(message.ID, "原登录已失效，未自动发送")
				continue
			}
			s.interruptMessages(conversation, message.TargetTurnID, "原运行或授权已变化，未自动发送")
			continue
		}
		run.Execute(func(Event) error { return nil })
	}
}

func (s *Service) waitMessageRetry() bool {
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-s.backgroundCtx.Done():
		return false
	}
}

func (s *Service) interruptMessage(id idgen.ID, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = s.db.ExecContext(ctx, "UPDATE ai_user_messages SET status='interrupted',error=$2 WHERE id=$1 AND status='pending'", id, reason)
	s.mu.Lock()
	delete(s.messageSessions, id)
	s.mu.Unlock()
}

func (s *Service) messageCancelled(id idgen.ID) bool {
	ctx, cancel := context.WithTimeout(s.backgroundCtx, 3*time.Second)
	defer cancel()
	var cancelled bool
	err := s.db.QueryRowContext(ctx, "SELECT status='cancelled' FROM ai_user_messages WHERE id=$1", id).Scan(&cancelled)
	return err == nil && cancelled
}

func (s *Service) interruptMessages(conversation, throughTurn idgen.ID, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = s.db.ExecContext(ctx, "UPDATE ai_user_messages SET status='interrupted',error=$2 WHERE conversation_id=$1 AND status='pending' AND target_turn_id<=$3", conversation, reason, throughTurn)
	s.clearMessageSessions(conversation, throughTurn)
}

func (s *Service) clearMessageSessions(conversation, throughTurn idgen.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, message := range s.messageSessions {
		if message.conversation == conversation && message.targetTurn <= throughTurn {
			delete(s.messageSessions, id)
		}
	}
}
