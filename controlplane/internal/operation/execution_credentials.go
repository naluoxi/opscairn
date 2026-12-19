package operation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// CredentialArtifact is exclusively a human-facing authenticated download.
// It is not registered as an AI tool, nor included in turn/history responses.
func (s *ExecutionService) CredentialArtifact(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) ([]byte, error) {
	if err := s.identity(ctx, actor, token); err != nil {
		return nil, err
	}
	var encryptedRequest, encryptedResult []byte
	err := s.db.QueryRowContext(ctx, `SELECT o.encrypted_request,o.encrypted_result FROM execution_operations o
JOIN ai_conversations c ON c.id=o.conversation_id
WHERE o.id=$1 AND o.user_id=$2 AND o.conversation_id=$3 AND o.action='execute_shell'
AND c.user_id=$2 AND NOT c.archived AND o.status IN ('completed','failed','unknown')`, id, actor.ID, conversation).Scan(&encryptedRequest, &encryptedResult)
	if err != nil {
		return nil, authz.ErrNotFound
	}
	plain, err := s.vault.Open(operationAAD(id), encryptedRequest)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var sealed sealedExecution
	if json.Unmarshal(plain, &sealed) != nil || sealed.Action != "execute_shell" || !sealed.Request.PrivateOutput || sealed.Request.InputRef != 0 || sealed.Binding.Resource.Kind != "host" || sealed.Binding.Transport != "agent" {
		return nil, ErrExecution
	}
	if err := s.resource(ctx, actor, token, sealed.Binding); err != nil {
		return nil, err
	}
	result, err := s.vault.Open("execution-result:"+fmt.Sprint(id), encryptedResult)
	if err != nil {
		return nil, err
	}
	defer clear(result)
	var data struct {
		Credential privateExecutionCredential `json:"private_credential"`
	}
	if json.Unmarshal(result, &data) != nil || len(data.Credential.Secret) == 0 || len(data.Credential.Secret) > 256 || len(data.Credential.Content) > maxPrivateArtifactBytes {
		return nil, ErrExecution
	}
	defer data.Credential.clear()
	if err := s.audit.AuditEvent(ctx, actor.Username, "execution.credential.download", fmt.Sprint(id), auth.UserAudit(actor.ID, "succeeded", "")); err != nil {
		return nil, err
	}
	if len(data.Credential.Content) != 0 {
		return append([]byte(nil), data.Credential.Content...), nil
	}
	return []byte(fmt.Sprintf("Generated secret: %s\n", data.Credential.Secret)), nil
}
