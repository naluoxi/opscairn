package operation

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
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
			items := make([]*managedExecution, 0, len(s.sessions))
			for _, item := range s.sessions {
				items = append(items, item)
			}
			s.mu.Unlock()
			for _, item := range items {
				if s.ctx.Err() != nil {
					return
				}
				if !item.op.TryLock() {
					// Active actions and approval waits perform their own checks.
					continue
				}
				if item.job != nil && item.job.isActive() {
					item.op.Unlock()
					continue
				}
				check, cancel := context.WithTimeout(s.ctx, 3*time.Second)
				valid := s.validIdleSession(check, item)
				cancel()
				if s.ctx.Err() != nil {
					item.op.Unlock()
					return
				}
				if !valid || now.Sub(item.touched) >= executionIdleLease {
					s.retire(item, "expired_or_revoked")
				}
				item.op.Unlock()
			}
		}
	}
}

func (s *ExecutionService) validIdleSession(ctx context.Context, item *managedExecution) bool {
	var valid bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id
WHERE s.id=$1 AND s.user_id=$2 AND s.revoked_at IS NULL AND s.expires_at>now() AND u.enabled)`, item.login, item.owner).Scan(&valid); err != nil || !valid {
		return false
	}
	actor := &auth.User{ID: item.owner}
	valid, err := s.canAccessBinding(ctx, actor, item.binding)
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
	if err := s.audit.AuditEvent(ctx, fmt.Sprint(item.owner), "execution.session.retired", fmt.Sprint(item.binding.ID), auth.UserAudit(item.owner, retirementOutcome, reason)); err != nil {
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
