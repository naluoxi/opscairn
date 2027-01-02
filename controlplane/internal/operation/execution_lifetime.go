package operation

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

const executionIdleLease = 10 * time.Minute

func (s *ExecutionService) maintain() {
	defer s.workers.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	cleanup := time.NewTicker(time.Minute)
	defer cleanup.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-cleanup.C:
			ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
			_, err := s.db.ExecContext(ctx, `DELETE FROM ai_private_inputs p WHERE expires_at<=now()
 OR NOT EXISTS (SELECT 1 FROM sessions s WHERE s.id=p.session_hash AND s.revoked_at IS NULL AND s.expires_at>now())
 OR NOT EXISTS (SELECT 1 FROM ai_conversations c WHERE c.id=p.conversation_id AND NOT c.archived)
 OR NOT EXISTS (SELECT 1 FROM agents a WHERE a.id=p.agent_id AND a.host_id=p.host_id AND a.revoked_at IS NULL)
 OR (encrypted_input IS NULL AND NOT EXISTS (SELECT 1 FROM ai_tool_calls t WHERE t.id=p.tool_id AND t.status='running'))`)
			cancel()
			if err != nil && s.ctx.Err() == nil {
				log.Print("private input cleanup failed")
			}
		case now := <-ticker.C:
			s.mu.Lock()
			ids := make([]idgen.ID, 0, len(s.sessions))
			for id := range s.sessions {
				ids = append(ids, id)
			}
			s.mu.Unlock()
			for _, id := range ids {
				if s.ctx.Err() != nil {
					return
				}
				s.reviewIdleSession(id, now)
			}
		}
	}
}

func (s *ExecutionService) reviewIdleSession(id idgen.ID, now time.Time) {
	// Keep the short snapshot invisible to lockSession. Never wait for an
	// operation under s.mu: active actions and approvals check their own grants.
	s.mu.Lock()
	item := s.sessions[id]
	if item == nil || !item.op.TryLock() {
		s.mu.Unlock()
		return
	}
	binding, touched, job := item.binding, item.touched, item.job
	item.op.Unlock()
	s.mu.Unlock()

	if job != nil && job.isActive() {
		return
	}
	if now.Sub(touched) < executionIdleLease {
		check, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		var valid bool
		if item.direct != nil {
			valid = s.checkOwner(check, executionOwner{actor: item.direct.Actor, direct: item.direct}, binding) == nil
		} else {
			valid = s.validIdleSession(check, item.owner, item.conversation, binding)
		}
		cancel()
		if valid {
			return
		}
	}

	// A command may have started, completed or closed this session during
	// the lookup. Only retire the exact idle session we reviewed.
	s.mu.Lock()
	if s.ctx.Err() != nil || s.sessions[id] != item || !item.op.TryLock() {
		s.mu.Unlock()
		return
	}
	if item.binding.Revision != binding.Revision || item.touched != touched || item.job != job {
		item.op.Unlock()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	defer item.op.Unlock()
	if now.Sub(touched) >= executionIdleLease {
		item.binding.IdleExpired = true
		s.retire(item, "idle_expired")
		return
	}
	s.retire(item, "expired_or_revoked")
}

func (s *ExecutionService) validIdleSession(ctx context.Context, owner, conversation idgen.ID, binding executionBinding) bool {
	var valid bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id
JOIN ai_conversations c ON c.user_id=u.id WHERE c.id=$1 AND NOT c.archived AND s.user_id=$2 AND s.revoked_at IS NULL AND s.expires_at>now() AND u.enabled)`, conversation, owner).Scan(&valid); err != nil || !valid {
		return false
	}
	actor := &auth.User{ID: owner}
	valid, err := s.canAccessBinding(ctx, actor, binding)
	return err == nil && valid
}

// Retirement releases only this execution session. It cannot create a new
// shell, select another path, or turn an uncertain operation into a retry.
func (s *ExecutionService) retire(item *managedExecution, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if item.database != nil {
		item.database.Close()
	}
	item.binding.State = "closed"
	if item.binding.Transport == "agent" {
		response, err := s.hub.ExchangeExecution(ctx, item.binding.AgentID, execution.Request{Action: "close", Instance: item.binding.Instance, Session: item.binding.RemoteID})
		if err != nil || response.Error != "" {
			item.binding.State = "lost"
		}
	}
	item.binding.Revision++
	retirementOutcome := "succeeded"
	if item.binding.State == "lost" {
		retirementOutcome = "unknown"
	}
	if err := s.saveSession(ctx, item); err != nil {
		retirementOutcome = "unknown"
		log.Printf("Failed to save execution session retirement state session=%d", item.binding.ID)
	}
	detail := bindingAudit(auth.UserAudit(item.owner, retirementOutcome, reason), item.binding)
	if err := s.audit.AuditEvent(ctx, fmt.Sprint(item.owner), "execution.session.retired", fmt.Sprint(item.binding.ID), detail); err != nil {
		log.Printf("Failed to record execution session retirement audit event session=%d", item.binding.ID)
	}
	s.removeSession(item)
}

// Opening was never dispatched, so no remote process or database connection can
// exist. Cancel the local reservation immediately instead of leaking its quota.
func (s *ExecutionService) discardOpening(item *managedExecution) {
	item.binding.State = "closed"
	item.binding.Revision++
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.saveSession(ctx, item); err != nil {
		log.Printf("Failed to record cancellation of an undispatched session session=%d", item.binding.ID)
	}
	s.removeSession(item)
}
