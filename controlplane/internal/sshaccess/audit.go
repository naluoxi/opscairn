package sshaccess

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var errCredentialInUse = errors.New("凭据仍被连接引用，请先替换或移除引用")

func credentialAudit(actor *auth.User, credential, connection, host idgen.ID, change string) auth.AuditDetail {
	if credential < 0 {
		credential = 0
	}
	if connection < 0 {
		connection = 0
	}
	if host < 0 {
		host = 0
	}
	detail := auth.AuditDetail{Outcome: "succeeded", ActorType: "unknown", CredentialID: credential, ConnectionID: connection, HostID: host, ChangeKind: change}
	if actor != nil && actor.ID > 0 {
		detail.ActorType, detail.ActorID = "user", actor.ID
	}
	return detail
}

// Registered before a business transaction's Rollback defer, so a rejected
// operation is recorded independently only after the business transaction ends.
func (s *Service) recordCredentialFailure(actor *auth.User, action string, target idgen.ID, detail auth.AuditDetail, operationErr *error) {
	if *operationErr == nil {
		return
	}
	if s.audit == nil {
		*operationErr = auth.ErrAuditUnavailable
		return
	}
	if detail.Outcome != "unknown" {
		detail.Outcome = "failed"
	}
	if detail.ReasonCode == "" {
		detail.ReasonCode = "operation_failed"
	}
	switch {
	case errors.Is(*operationErr, ErrDenied), errors.Is(*operationErr, authz.ErrDenied):
		detail.Outcome, detail.ReasonCode = "denied", "access_denied"
	case errors.Is(*operationErr, agentapi.ErrAgentUpdating):
		detail.ReasonCode = "agent_updating"
	case errors.Is(*operationErr, ErrInvalid):
		detail.ReasonCode = "invalid_input"
	case errors.Is(*operationErr, ErrNotFound):
		detail.ReasonCode = "not_found"
	case errors.Is(*operationErr, errCredentialInUse):
		detail.ReasonCode = "credential_in_use"
	case errors.Is(*operationErr, credential.ErrUnavailable):
		detail.ReasonCode = "credential_unavailable"
	case errors.Is(*operationErr, auth.ErrAuditUnavailable):
		detail.ReasonCode = "audit_unavailable"
	}
	if detail.Outcome == "unknown" {
		detail.ReasonCode = "storage_error"
	}
	name := "unknown"
	if actor != nil && actor.ID > 0 {
		name = actor.Username
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.audit.AuditEvent(ctx, name, action+".failed", strconv.FormatInt(int64(target), 10), detail); err != nil {
		*operationErr = auth.ErrAuditUnavailable
	}
}

func connectionAudit(actor *auth.User, connection Connection, credential idgen.ID, credentialName, hostName string) auth.AuditDetail {
	detail := credentialAudit(actor, credential, connection.ID, connection.HostID, "")
	detail.ResourceType, detail.ResourceName = "ssh_connection", connection.Name
	detail.ResourceContext, detail.AuthenticationUsername = connection.Username, connection.Username
	detail.ConnectionName, detail.CredentialName, detail.HostName = connection.Name, credentialName, hostName
	detail.AuthenticationType = connection.AuthType
	return detail
}

// The caller has authorized the asset. Keep its recorded name stable until the
// same configuration transaction and success audit have committed.
func hostAuditName(ctx context.Context, tx *sql.Tx, host idgen.ID, detail *auth.AuditDetail) error {
	return tx.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR SHARE", host).Scan(&detail.HostName)
}
