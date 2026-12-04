package gateway

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type credentialAuditKey struct{}
type credentialAuditStateKey struct{}
type agentAuditKey struct{}
type agentAudit func(string) error
type credentialAudit func(idgen.ID, idgen.ID, string) error

// ReportCredential binds a gateway event to the credential actually selected by
// the SSH connector. It does not fetch current configuration after the fact.
func ReportCredential(ctx context.Context, connection, credential idgen.ID, kind string) error {
	if before, ok := ctx.Value(credentialAuditKey{}).(credentialAudit); ok {
		return before(connection, credential, kind)
	}
	return auth.ErrAuditInvalid
}

func (s *Service) admissionAudit(ctx context.Context, actor *auth.User, action, target string, p Path, detail *auth.AuditDetail) (context.Context, error) {
	detail.Outcome, detail.ActorType, detail.ActorID = "requested", "user", actor.ID
	detail.ResourceType = "gateway"
	if p.SSH == 0 {
		detail.HostID = p.Agent
		if err := s.db.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1", p.Agent).Scan(&detail.HostName); err != nil {
			return ctx, err
		}
		detail.ResourceName, detail.AgentName = detail.HostName, detail.HostName
		detail.AuthenticationType = "agent_identity"
		before := agentAudit(func(agent string) error {
			detail.AgentID = agent
			return s.audit.AuditEvent(ctx, actor.Username, action, target, *detail)
		})
		return context.WithValue(ctx, agentAuditKey{}, before), nil
	}
	if err := s.db.QueryRowContext(ctx, `SELECT c.credential_id,k.kind,c.name,c.username,k.name,h.name FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id JOIN hosts h ON h.id=c.host_id WHERE c.id=$1`, p.SSH).Scan(&detail.CredentialID, &detail.AuthenticationType, &detail.ConnectionName, &detail.AuthenticationUsername, &detail.CredentialName, &detail.HostName); err != nil {
		return ctx, err
	}
	detail.ConnectionID, detail.ResourceName = p.SSH, detail.ConnectionName
	if detail.ResourceContext == "" {
		detail.ResourceContext = detail.AuthenticationUsername
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, action, target, *detail); err != nil {
		return ctx, err
	}
	observed := &atomic.Bool{}
	before := credentialAudit(func(connection, credential idgen.ID, kind string) error {
		if connection != p.SSH || credential != detail.CredentialID || kind != detail.AuthenticationType {
			return auth.ErrAuditInvalid
		}
		observed.Store(true)
		return nil
	})
	ctx = context.WithValue(ctx, credentialAuditStateKey{}, observed)
	return context.WithValue(ctx, credentialAuditKey{}, before), nil
}

func gatewayTarget(kind string, id idgen.ID) string { return fmt.Sprintf("%s:%d", kind, id) }

func credentialAuditObserved(ctx context.Context) bool {
	observed, ok := ctx.Value(credentialAuditStateKey{}).(*atomic.Bool)
	return ok && observed.Load()
}
