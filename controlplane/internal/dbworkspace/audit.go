package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
)

func connectionAudit(actor *auth.User, c Connection, outcome string) auth.AuditDetail {
	detail := auth.AuditDetail{
		Outcome:                outcome,
		ActorType:              "unknown",
		ConnectionID:           c.ID,
		CredentialID:           c.credentialID,
		ConnectionVersion:      c.Version,
		AuthenticationType:     "database_password",
		ResourceType:           "database_connection",
		ResourceName:           c.Name,
		ConnectionName:         c.Name,
		AuthenticationUsername: c.Username,
	}
	if c.Username != "" || c.Database != "" {
		detail.ResourceContext = c.Username + "@" + c.Database
	}
	if actor != nil && actor.ID > 0 {
		detail.ActorID, detail.ActorType = actor.ID, "user"
	}
	return detail
}

// Registered before the business transaction's rollback defer, so a failure
// record is committed independently after the attempted change is rolled back.
func (s *Service) recordChangeFailure(actor *auth.User, action string, detail auth.AuditDetail, committed bool, operationErr error) error {
	if operationErr == nil {
		return nil
	}
	detail.Outcome, detail.ReasonCode = "failed", "operation_failed"
	switch {
	case errors.Is(operationErr, authz.ErrDenied):
		detail.Outcome, detail.ReasonCode = "denied", "access_denied"
	case errors.Is(operationErr, ErrInvalid):
		detail.ReasonCode = "invalid_input"
	case errors.Is(operationErr, authz.ErrNotFound), errors.Is(operationErr, sql.ErrNoRows):
		detail.ReasonCode = "not_found"
	case errors.Is(operationErr, ErrConflict):
		detail.ReasonCode = "conflict"
	case errors.Is(operationErr, ErrUnavailable), errors.Is(operationErr, credential.ErrUnavailable):
		detail.ReasonCode = "credential_unavailable"
	case errors.Is(operationErr, auth.ErrAuditUnavailable):
		detail.ReasonCode = "audit_unavailable"
	}
	if committed {
		// A COMMIT error cannot prove that the transaction did not commit.
		detail.Outcome, detail.ReasonCode = "unknown", "storage_error"
	}
	name := ""
	if detail.ActorType == "user" {
		name = actor.Username
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if s == nil || s.audit == nil || s.audit.AuditEvent(ctx, name, action+"."+detail.Outcome, fmt.Sprint(detail.ConnectionID), detail) != nil {
		return auth.ErrAuditUnavailable
	}
	return operationErr
}

func executionRequestAudit(ctx context.Context, actor *auth.User, c Connection, note string) auth.AuditDetail {
	detail := auth.UserAudit(actor.ID, "requested", note)
	detail.OperationID = auth.AuditOperation(ctx)
	detail.ConnectionID, detail.ResourceType, detail.ResourceName = c.ID, "database_connection", c.Name
	return detail
}
