package authz

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Service) recordPasswordResetFailure(ctx context.Context, actor *auth.User, target idgen.ID, cause error, commitAttempted bool, targetName string) error {
	detail := auth.AuditDetail{ActorType: "unknown", Outcome: "failed", ReasonCode: "storage_error", ChangeKind: "password_reset", ResourceType: "user", ResourceName: targetName, UserName: targetName, ResourceContext: "密码重置请求"}
	name := "unknown"
	if actor != nil && actor.ID > 0 {
		name, detail.ActorID, detail.ActorType = actor.Username, actor.ID, "user"
	}
	switch {
	case errors.Is(cause, ErrDenied):
		detail.Outcome, detail.ReasonCode = "denied", "access_denied"
	case errors.Is(cause, ErrInvalid):
		detail.ReasonCode = "invalid_input"
	case errors.Is(cause, auth.ErrFactor):
		detail.ReasonCode = "authentication_failed"
	case errors.Is(cause, ErrNotFound):
		detail.ReasonCode = "not_found"
	case errors.Is(cause, ErrConflict):
		detail.ReasonCode = "conflict"
	case errors.Is(cause, auth.ErrAuditUnavailable):
		detail.ReasonCode = "audit_unavailable"
	}
	if commitAttempted {
		detail.Outcome = "unknown"
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.audit.AuditEvent(auditCtx, name, "user.password.reset.failed", fmt.Sprint(target), detail); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}
