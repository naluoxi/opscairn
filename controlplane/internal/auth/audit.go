package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var (
	ErrAuditUnavailable = errors.New("审计记录写入失败")
	ErrAuditInvalid     = errors.New("审计事件无效")
)

type auditOperationKey struct{}

// Audit operations are server-generated. Writers opt in explicitly so unrelated
// events on the same context (e.g. credential changes) stay independent.
func NewAuditOperation(prefix string) string { return prefix + ":" + uuid.NewString() }

func WithAuditOperation(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, auditOperationKey{}, id)
}

func AuditOperation(ctx context.Context) string {
	id, _ := ctx.Value(auditOperationKey{}).(string)
	return id
}

type AuditRelatedResource struct {
	ResourceType        string   `json:"resource_type"`
	ResourceID          idgen.ID `json:"resource_id"`
	ResourceName        string   `json:"resource_name"`
	ChangeKind          string   `json:"change_kind"`
	Permissions         []string `json:"permissions,omitempty"`
	PreviousPermissions []string `json:"previous_permissions,omitempty"`
}

// AuditDetail admits explicit, non-secret event facts; never serialize request
// bodies, credential values, token hashes or driver errors into this structure.
type AuditDetail struct {
	Version                   int        `json:"version"`
	OperationID               string     `json:"operation_id,omitempty"`
	Outcome                   string     `json:"outcome"`
	ReasonCode                string     `json:"reason_code,omitempty"`
	ActorType                 string     `json:"actor_type,omitempty"`
	ActorID                   idgen.ID   `json:"actor_id,omitempty"`
	ResourceType              string     `json:"resource_type,omitempty"`
	ResourceName              string     `json:"resource_name,omitempty"`
	ResourceContext           string     `json:"resource_context,omitempty"`
	PreviousResourceName      string     `json:"previous_resource_name,omitempty"`
	CredentialName            string     `json:"credential_name,omitempty"`
	PreviousCredentialName    string     `json:"previous_credential_name,omitempty"`
	ConnectionName            string     `json:"connection_name,omitempty"`
	HostName                  string     `json:"host_name,omitempty"`
	UserName                  string     `json:"user_name,omitempty"`
	AgentName                 string     `json:"agent_name,omitempty"`
	ExecutionLabel            string     `json:"execution_label,omitempty"`
	AuthenticationUsername    string     `json:"authentication_username,omitempty"`
	CredentialID              idgen.ID   `json:"credential_id,omitempty"`
	PreviousCredentialID      idgen.ID   `json:"previous_credential_id,omitempty"`
	ConnectionID              idgen.ID   `json:"connection_id,omitempty"`
	ConnectionVersion         idgen.Long `json:"connection_version,omitempty"`
	HostID                    idgen.ID   `json:"host_id,omitempty"`
	AgentID                   string     `json:"agent_id,omitempty"`
	TokenID                   idgen.ID   `json:"token_id,omitempty"`
	ExecutionID               idgen.ID   `json:"execution_id,omitempty"`
	TransactionID             idgen.ID   `json:"transaction_id,omitempty"`
	Revision                  idgen.Long `json:"revision,omitempty"`
	UpdatedRows               string     `json:"updated_rows,omitempty"`
	AffectedKnown             *bool      `json:"affected_known,omitempty"`
	TransactionOutcome        string     `json:"transaction_outcome,omitempty"`
	SessionID                 string     `json:"session_id,omitempty"`
	ChangeKind                string     `json:"change_kind,omitempty"`
	AuthenticationType        string     `json:"authentication_type,omitempty"`
	ChangedFields             []string   `json:"changed_fields,omitempty"`
	ExpiresAt                 *time.Time `json:"expires_at,omitempty"`
	CertificateNotAfter       *time.Time `json:"certificate_not_after,omitempty"`
	PublicFingerprint         string     `json:"public_fingerprint,omitempty"`
	PreviousPublicFingerprint string     `json:"previous_public_fingerprint,omitempty"`
	CertificateSerial         string     `json:"certificate_serial,omitempty"`
	CertificateKind           string     `json:"certificate_kind,omitempty"`
	WorkspaceIdentity         string     `json:"workspace_identity,omitempty"`
	WorkspaceSkipRequested    bool       `json:"workspace_skip_requested,omitempty"`
	OwnerUID                  *uint32    `json:"owner_uid,omitempty"`
	OwnerGID                  *uint32    `json:"owner_gid,omitempty"`
	PreviousOwnerUID          *uint32    `json:"previous_owner_uid,omitempty"`
	PreviousOwnerGID          *uint32    `json:"previous_owner_gid,omitempty"`
	DestinationPath           string     `json:"destination_path,omitempty"`
	Mode                      string     `json:"mode,omitempty"`
	PreviousMode              string     `json:"previous_mode,omitempty"`
	Path                      string     `json:"path,omitempty"`
	Shell                     string     `json:"shell,omitempty"`
	Cols                      int        `json:"cols,omitempty"`
	Rows                      int        `json:"rows,omitempty"`
	Context                   string     `json:"context,omitempty"`

	RelatedResources []AuditRelatedResource `json:"related_resources,omitempty"`
}

var auditOperation = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,47}:[A-Za-z0-9_-]{1,64}$`)
var auditMode = regexp.MustCompile(`^[0-7]{4}$`)

var auditRows = regexp.MustCompile(`^[0-9]{1,32}$`)

var auditCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
var auditWorkspaceIdentity = regexp.MustCompile(`^sandbox:[a-f0-9]{32}$`)

func encodeAuditDetail(detail AuditDetail) ([]byte, error) {
	if detail.WorkspaceIdentity != "" && !auditWorkspaceIdentity.MatchString(detail.WorkspaceIdentity) {
		return nil, ErrAuditInvalid
	}
	if detail.OperationID != "" && !auditOperation.MatchString(detail.OperationID) {
		return nil, ErrAuditInvalid
	}
	for _, mode := range []string{detail.Mode, detail.PreviousMode} {
		if mode != "" && !auditMode.MatchString(mode) {
			return nil, ErrAuditInvalid
		}
	}
	detail.Version = 1
	switch detail.Outcome {
	case "requested", "dispatched", "succeeded", "failed", "denied", "unknown":
	default:
		return nil, ErrAuditInvalid
	}
	switch detail.ReasonCode {
	case "", "access_denied", "invalid_input", "not_found", "conflict", "credential_in_use", "credential_unavailable", "authentication_failed", "token_invalid", "storage_error", "certificate_issue_failed", "operation_failed", "save_unconfirmed", "origin_denied", "rate_limited", "audit_unavailable", "certificate_untrusted", "protocol_error", "connection_failed", "agent_updating", "cleanup_pending", "personal_space_unavailable":
	default:
		return nil, ErrAuditInvalid
	}
	switch detail.ActorType {
	case "", "user", "cli", "system", "agent", "unknown":
	default:
		return nil, ErrAuditInvalid
	}
	if !knownAuditResourceType(detail.ResourceType) {
		return nil, ErrAuditInvalid
	}
	for _, name := range []string{detail.ResourceName, detail.PreviousResourceName, detail.CredentialName, detail.PreviousCredentialName, detail.ConnectionName, detail.HostName, detail.UserName, detail.AgentName, detail.ExecutionLabel} {
		if len(name) > 256 {
			return nil, ErrAuditInvalid
		}
	}
	if len(detail.ResourceContext) > 512 || len(detail.AuthenticationUsername) > 128 {
		return nil, ErrAuditInvalid
	}
	for _, resource := range detail.RelatedResources {
		if (resource.ResourceType != "asset" && resource.ResourceType != "user" && resource.ResourceType != "ssh_connection" && resource.ResourceType != "rdp_connection" && resource.ResourceType != "vnc_connection") || resource.ResourceID <= 0 || len(resource.ResourceName) > 256 {
			return nil, ErrAuditInvalid
		}
		switch resource.ChangeKind {
		case "granted", "revoked", "updated":
		default:
			return nil, ErrAuditInvalid
		}
		for _, permissions := range [][]string{resource.Permissions, resource.PreviousPermissions} {
			for _, permission := range permissions {
				switch permission {
				case "visible", "agent_terminal", "ssh_terminal", "vnc_desktop", "rdp_desktop", "docker_view", "docker_logs", "docker_control", "execute_sql":
				default:
					return nil, ErrAuditInvalid
				}
			}
		}
	}
	switch detail.AuthenticationType {
	case "", "ssh_password", "ssh_private_key", "database_password", "agent_identity":
	default:
		return nil, ErrAuditInvalid
	}
	for _, id := range []idgen.ID{detail.ActorID, detail.CredentialID, detail.PreviousCredentialID, detail.ConnectionID, detail.HostID, detail.TokenID, detail.ExecutionID, detail.TransactionID} {
		if id < 0 {
			return nil, ErrAuditInvalid
		}
	}
	if detail.ConnectionVersion < 0 || len(detail.DestinationPath) > 4096 || len(detail.Path) > 4096 || len(detail.Context) > 64*1024 || len(detail.ChangedFields) > 16 {
		return nil, ErrAuditInvalid
	}
	if detail.Cols < 0 || detail.Cols > 1000 || detail.Rows < 0 || detail.Rows > 1000 {
		return nil, ErrAuditInvalid
	}
	if len(detail.PublicFingerprint) > 256 || len(detail.PreviousPublicFingerprint) > 256 || len(detail.CertificateSerial) > 128 {
		return nil, ErrAuditInvalid
	}
	if detail.Revision < 0 || (detail.UpdatedRows != "" && !auditRows.MatchString(detail.UpdatedRows)) {
		return nil, ErrAuditInvalid
	}
	switch detail.TransactionOutcome {
	case "", "committed", "rolled_back", "commit_acknowledged", "rollback_acknowledged", "unknown":
	default:
		return nil, ErrAuditInvalid
	}
	if detail.ChangeKind != "" && !auditCode.MatchString(detail.ChangeKind) {
		return nil, ErrAuditInvalid
	}
	for _, field := range detail.ChangedFields {
		if !auditCode.MatchString(field) {
			return nil, ErrAuditInvalid
		}
	}
	encoded, err := json.Marshal(detail)
	if err != nil || len(encoded) > 128*1024 {
		return nil, ErrAuditInvalid
	}
	return encoded, nil
}

// UserAudit records an explicit outcome at the point where the event occurs.
// Context is opaque and must never be used to deduce an outcome.
func UserAudit(userID idgen.ID, outcome, context string) AuditDetail {
	return AuditDetail{ActorID: userID, ActorType: "user", Outcome: outcome, Context: context}
}

// CompletionAudit translates the terminal states shared by operations and AI
// turns. Cancellation is a known event, but says nothing about side effects.
func CompletionAudit(userID idgen.ID, status, context string) AuditDetail {
	detail := UserAudit(userID, "unknown", context)
	switch status {
	case "completed":
		detail.Outcome = "succeeded"
	case "failed", "interrupted":
		detail.Outcome = "failed"
	case "cancelled":
		detail.ChangeKind = "cancelled"
	}
	return detail
}

func (s *Service) AuditEvent(ctx context.Context, actor, action, target string, detail AuditDetail) error {
	encoded, err := encodeAuditDetail(detail)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit_logs(id,actor,action,target,detail) VALUES($1,$2,$3,$4,$5::jsonb)`, s.ids.NewID(), actor, action, target, string(encoded)); err != nil {
		// Do not echo detail or database diagnostics: these are not an audit row.
		log.Printf("[audit] failed to persist event action=%s target=%s", action, target)
		return ErrAuditUnavailable
	}
	return nil
}

// Success events share the business transaction. Callers record failures only
// after that transaction has rolled back, using an independent bounded context.
func (s *Service) AuditEventInTx(ctx context.Context, tx *sql.Tx, actor, action, target string, detail AuditDetail) error {
	encoded, err := encodeAuditDetail(detail)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor,action,target,detail) VALUES($1,$2,$3,$4,$5::jsonb)`, s.ids.NewID(), actor, action, target, string(encoded)); err != nil {
		return ErrAuditUnavailable
	}
	return nil
}
