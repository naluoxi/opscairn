package operation

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const maxPrivateArtifactBytes = 64 * 1024

type privateExecutionCredential struct {
	Secret  []byte `json:"secret"`
	Content []byte `json:"content,omitempty"`
}

func (p *privateExecutionCredential) clear() {
	clear(p.Secret)
	clear(p.Content)
}

func credentialArtifact(id idgen.ID, description string) map[string]any {
	label := strings.TrimSpace(description)
	if label == "" {
		label = "私密执行结果"
	}
	if characters := []rune(label); len(characters) > 80 {
		label = string(characters[:80]) + "…"
	}
	return map[string]any{"id": id, "label": label}
}

// Called after consume and before dispatch. The recovery value is durable
// before any remote effect; only its Vault envelope remains in a live job.
func (s *ExecutionService) preparePrivateShell(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID, request ExecutionRequest, binding executionBinding) ([]byte, error) {
	if !request.PrivateOutput || binding.Transport != "agent" || binding.Resource.Kind != "host" || id <= 0 || request.CredentialRef == id {
		return nil, executionFailure("private_execution_invalid", "私密执行参数无效")
	}
	if err := s.resource(ctx, actor, token, binding); err != nil {
		return nil, err
	}
	if request.InputRef != 0 {
		// Do not make a second durable copy of external input in the job ledger.
		if _, err := s.resolveInput(ctx, actor, token, conversation, request, binding, false); err != nil {
			return nil, err
		}
		pending, _ := json.Marshal(map[string]any{"execution_id": id, "running": true, "status": "running", "outcome_known": false})
		return nil, s.storePrivatePending(ctx, actor, token, conversation, id, pending)
	}
	private := privateExecutionCredential{}
	defer private.clear()
	if request.CredentialRef != 0 {
		var encryptedRequest, encryptedResult []byte
		err := s.db.QueryRowContext(ctx, `SELECT o.encrypted_request,o.encrypted_result FROM execution_operations o
JOIN ai_conversations c ON c.id=o.conversation_id
WHERE o.id=$1 AND o.user_id=$2 AND o.session_hash=$3 AND o.conversation_id=$4 AND o.action='execute_shell'
AND c.user_id=$2 AND NOT c.archived AND o.status IN ('completed','failed','unknown')`, request.CredentialRef, actor.ID, secrets.Hash(token), conversation).Scan(&encryptedRequest, &encryptedResult)
		if err != nil {
			return nil, authz.ErrNotFound
		}
		plain, err := s.vault.Open(operationAAD(request.CredentialRef), encryptedRequest)
		if err != nil {
			return nil, err
		}
		defer clear(plain)
		var previous sealedExecution
		if json.Unmarshal(plain, &previous) != nil || previous.Action != "execute_shell" || !previous.Request.PrivateOutput || previous.Binding.Resource != binding.Resource || previous.Binding.Transport != "agent" {
			return nil, executionFailure("credential_reference_invalid", "私密凭据引用不属于当前目标")
		}
		result, err := s.vault.Open("execution-result:"+fmt.Sprint(request.CredentialRef), encryptedResult)
		if err != nil {
			return nil, err
		}
		defer clear(result)
		var stored struct {
			Private privateExecutionCredential `json:"private_credential"`
		}
		if json.Unmarshal(result, &stored) != nil {
			return nil, ErrExecution
		}
		defer stored.Private.clear()
		if len(stored.Private.Secret) == 0 || len(stored.Private.Secret) > 256 {
			return nil, executionFailure("credential_reference_invalid", "私密凭据引用已失效")
		}
		private.Secret = append([]byte(nil), stored.Private.Secret...)
	} else {
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, executionFailure("credential_generation_failed", "无法生成私密执行凭据")
		}
		private.Secret = []byte(base64.RawURLEncoding.EncodeToString(random[:]))
		clear(random[:])
	}
	encoded, err := json.Marshal(private)
	if err != nil {
		return nil, err
	}
	defer clear(encoded)
	pending, err := json.Marshal(map[string]any{"execution_id": id, "running": true, "status": "running", "outcome_known": false,
		"private_credential": private, "credential_artifact": credentialArtifact(id, request.Description)})
	if err != nil {
		return nil, err
	}
	defer clear(pending)
	if err := s.storePrivatePending(ctx, actor, token, conversation, id, pending); err != nil {
		return nil, err
	}
	return s.vault.Seal("execution-private:"+fmt.Sprint(id), encoded), nil
}

func (s *ExecutionService) storePrivatePending(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID, pending []byte) error {
	stored, err := s.db.ExecContext(ctx, `UPDATE execution_operations SET encrypted_result=$2
WHERE id=$1 AND user_id=$3 AND session_hash=$4 AND conversation_id=$5 AND action='execute_shell' AND status='running'`, id,
		s.vault.Seal("execution-result:"+fmt.Sprint(id), pending), actor.ID, secrets.Hash(token), conversation)
	if err != nil {
		return executionFailure("credential_storage_failed", "无法保存私密执行凭据")
	}
	if count, err := stored.RowsAffected(); err != nil || count != 1 {
		return ErrExecution
	}
	return nil
}

// These helpers own job.mu. Callers must not hold it, and must clear the returned
// transient secret immediately after sending its authenticated execution frame.
func (s *ExecutionService) privateShellSecret(job *shellExecutionJob) ([]byte, error) {
	job.mu.Lock()
	defer job.mu.Unlock()
	plain, err := s.vault.Open("execution-private:"+fmt.Sprint(job.id), job.privateCipher)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var private privateExecutionCredential
	if json.Unmarshal(plain, &private) != nil {
		return nil, ErrExecution
	}
	defer private.clear()
	if len(private.Secret) == 0 {
		return nil, ErrExecution
	}
	return append([]byte(nil), private.Secret...), nil
}

func (s *ExecutionService) privateJobStoredPayload(job *shellExecutionJob, public json.RawMessage, artifact []byte) ([]byte, error) {
	if !job.request.PrivateOutput || job.request.InputRef != 0 {
		return append([]byte(nil), public...), nil
	}
	if len(artifact) > maxPrivateArtifactBytes {
		return nil, executionFailure("private_output_limit", "私密执行结果超过容量限制")
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	plain, err := s.vault.Open("execution-private:"+fmt.Sprint(job.id), job.privateCipher)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var private privateExecutionCredential
	if json.Unmarshal(plain, &private) != nil || len(private.Secret) == 0 {
		return nil, ErrExecution
	}
	defer private.clear()
	if len(artifact) != 0 {
		clear(private.Content)
		private.Content = append([]byte(nil), artifact...)
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(public, &payload) != nil || payload == nil {
		return nil, ErrExecution
	}
	encoded, err := json.Marshal(private)
	if err != nil {
		return nil, err
	}
	defer clear(encoded)
	payload["private_credential"] = encoded
	payload["credential_artifact"], _ = json.Marshal(credentialArtifact(job.id, job.request.Description))
	stored, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	clear(job.privateCipher)
	job.privateCipher = s.vault.Seal("execution-private:"+fmt.Sprint(job.id), encoded)
	return stored, nil
}
