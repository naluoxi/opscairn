package operation_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/authtest"
)

// These are persistence and authorization boundary tests. They seed one receipt
// encrypted by the real Vault and use real PostgreSQL/auth/audit services; they
// do not execute a remote database mutation or validate a vendor model.
type credentialBoundaryFixture struct {
	base      *approvalReviewFixture
	auth      *auth.Service
	access    *authz.Service
	host      idgen.ID
	operation idgen.ID
	password  string
	content   string
}

func newCredentialBoundaryFixture(t *testing.T) *credentialBoundaryFixture {
	t.Helper()
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	service := auth.NewService(f.db, time.Hour, 4, f.ids)
	access := authz.NewService(f.db, service, f.ids)
	host, session, id := f.ids.NewID(), f.ids.NewID(), f.ids.NewID()
	if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES($1,'credential delivery host')", host); err != nil {
		t.Fatal(err)
	}
	if err := access.SetHostGrant(ctx, f.admin, f.actor.ID, authz.Grant{HostID: host, AgentTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	binding := map[string]any{
		"id": session, "transport": "agent", "resource": operation.ResourceRef{Kind: "host", ID: host},
		"name": "credential delivery host", "cwd": "/root", "state": "closed", "revision": 1,
		"agent_id": "receipt-only-agent", "instance": "receipt-only-instance", "remote_id": "receipt-only-session",
	}
	encodedBinding, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO execution_sessions
(id,user_id,session_hash,conversation_id,transport,resource_kind,resource_id,encrypted_binding,state,revision)
VALUES($1,$2,$3,$4,'agent','host',$5,$6,'closed',1)`, session, f.actor.ID, secrets.Hash(f.token), f.conversation,
		host, f.vault.Seal(fmt.Sprintf("execution-session:%d", session), encodedBinding)); err != nil {
		t.Fatal(err)
	}
	request := operation.ExecutionRequest{SessionID: session, Command: "printf 'private result' >&3", PrivateOutput: true,
		Description: "Execute the requested private command", Reason: "Deliver its private result to the requesting user"}
	sealed, err := json.Marshal(map[string]any{"action": "execute_shell", "request": request, "binding": binding})
	if err != nil {
		t.Fatal(err)
	}
	// This is a synthetic test value, never a development or remote credential.
	password := "boundary-test-generated-value-42"
	content := "Account: requested-account\nSecret: " + password + "\n"
	result, err := json.Marshal(map[string]any{
		"execution_id": id, "status": "completed", "outcome_known": true,
		"private_credential":  map[string]any{"secret": []byte(password), "content": []byte(content)},
		"credential_artifact": map[string]any{"id": id, "label": "Private execution result"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO execution_operations
(id,user_id,session_hash,conversation_id,execution_session_id,action,encrypted_request,request_sha256,mode,
policy_version,session_revision,requires_approval,mandatory,reason,decision,status,encrypted_result,expires_at,started_at,finished_at)
VALUES($1,$2,$3,$4,$5,'execute_shell',$6,$7,'review',1,1,true,true,'private_execution',
'allowed','completed',$8,now()+interval '1 hour',now(),now())`, id, f.actor.ID, secrets.Hash(f.token), f.conversation, session,
		f.vault.Seal(fmt.Sprintf("execution-operation:%d", id), sealed), fmt.Sprintf("%x", sha256.Sum256(sealed)),
		f.vault.Seal(fmt.Sprintf("execution-result:%d", id), result)); err != nil {
		t.Fatal(err)
	}
	return &credentialBoundaryFixture{base: f, auth: service, access: access, host: host, operation: id, password: password, content: content}
}

func (f *credentialBoundaryFixture) download(t *testing.T, actor *auth.User, token string, conversation idgen.ID) []byte {
	t.Helper()
	data, err := f.base.execution.CredentialArtifact(context.Background(), actor, token, conversation, f.operation)
	if err != nil {
		t.Fatalf("authorized credential download failed: %v", err)
	}
	if string(data) != f.content {
		t.Fatal("private download did not preserve the exact private artifact bytes")
	}
	return data
}

func TestExecutionCredentialArtifactStaysEncryptedAndOutsideModelResults(t *testing.T) {
	f := newCredentialBoundaryFixture(t)
	ctx := context.Background()
	var ciphertext []byte
	if err := f.base.db.QueryRow("SELECT encrypted_result FROM execution_operations WHERE id=$1", f.operation).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte(f.password)) || json.Valid(ciphertext) {
		t.Fatal("private credential was stored as plaintext instead of a Vault envelope")
	}
	plain, err := f.base.vault.Open(fmt.Sprintf("execution-result:%d", f.operation), ciphertext)
	if err != nil {
		t.Fatal("the real encrypted receipt did not retain its private recovery credential")
	}
	var private struct {
		Credential struct {
			Secret  []byte `json:"secret"`
			Content []byte `json:"content"`
		} `json:"private_credential"`
	}
	if json.Unmarshal(plain, &private) != nil || string(private.Credential.Secret) != f.password || string(private.Credential.Content) != f.content {
		t.Fatal("encrypted receipt lost the original secret or private output")
	}
	clear(private.Credential.Secret)
	clear(private.Credential.Content)
	clear(plain)
	outcome, err := f.base.execute(ctx, "get_execution_output", operation.ExecutionRequest{ExecutionID: f.operation}, nil)
	if err != nil || outcome.Failed || outcome.Stop || !json.Valid(outcome.Data) {
		t.Fatalf("read terminal management result: failed=%v stop=%v error=%v", outcome.Failed, outcome.Stop, err)
	}
	if bytes.Contains(outcome.Data, []byte(f.password)) || bytes.Contains(outcome.Data, []byte("private_credential")) {
		t.Fatal("the model-facing result exposed the private credential")
	}
	var public struct {
		Artifact struct {
			ID idgen.ID `json:"id"`
		} `json:"credential_artifact"`
	}
	if json.Unmarshal(outcome.Data, &public) != nil || public.Artifact.ID != f.operation {
		t.Fatal("the model-facing result lost the non-secret user download reference")
	}
	clear(f.download(t, f.base.actor, f.base.token, f.base.conversation))
	var downloads int
	if err := f.base.db.QueryRow(`SELECT count(*) FROM audit_logs
WHERE action='execution.credential.download' AND actor=$1 AND target=$2`, f.base.actor.Username, fmt.Sprint(f.operation)).Scan(&downloads); err != nil || downloads != 1 {
		t.Fatal("private download was not audited exactly once", err)
	}
	var leaked bool
	if err := f.base.db.QueryRow("SELECT EXISTS(SELECT 1 FROM audit_logs WHERE detail::text LIKE $1)", "%"+f.password+"%").Scan(&leaked); err != nil || leaked {
		t.Fatal("download audit included the private generated value", err)
	}
	if f.base.reviewer.calls.Load() != 0 {
		t.Fatal("credential retrieval unexpectedly sent material to the reviewer")
	}
}

func TestExecutionCredentialArtifactRequiresCurrentOwnerLoginAndAgentTerminalGrant(t *testing.T) {
	f := newCredentialBoundaryFixture(t)
	ctx := context.Background()
	other, password, err := f.auth.CreateUser(ctx, "credential-other-user")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := f.auth.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.access.SetHostGrant(ctx, f.base.admin, other.ID, authz.Grant{HostID: f.host, AgentTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		name  string
		actor *auth.User
		token string
	}{
		{"anonymous", nil, ""}, {"missing-actor", nil, f.base.token},
		{"missing-login", f.base.actor, ""}, {"unknown-login", f.base.actor, "unregistered-login"},
		{"other-owner-with-host-grant", other, otherToken}, {"mismatched-login", f.base.actor, otherToken},
	} {
		t.Run(item.name, func(t *testing.T) {
			data, err := f.base.execution.CredentialArtifact(ctx, item.actor, item.token, f.base.conversation, f.operation)
			if err == nil || len(data) != 0 {
				t.Fatal("unauthorized caller obtained private credential bytes")
			}
		})
	}
	clear(f.download(t, f.base.actor, f.base.token, f.base.conversation))
	if err := f.access.SetHostGrant(ctx, f.base.admin, f.base.actor.ID, authz.Grant{HostID: f.host}, true); err != nil {
		t.Fatal(err)
	}
	data, err := f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
	if !errors.Is(err, authz.ErrDenied) || len(data) != 0 {
		t.Fatal("view-only host access still allowed private credential download")
	}
	if err := f.access.SetHostGrant(ctx, f.base.admin, f.base.actor.ID, authz.Grant{HostID: f.host, AgentTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	clear(f.download(t, f.base.actor, f.base.token, f.base.conversation))
}

func TestExecutionCredentialArtifactAllowsOwnerNewLoginWithoutRevivingOldLogin(t *testing.T) {
	f := newCredentialBoundaryFixture(t)
	ctx := context.Background()
	const replacementPassword = "credential-owner-new-login-password"
	session, ticket := authtest.PasswordResetTicket(t, f.auth, f.base.admin, f.base.adminPassword, f.base.actor.ID, replacementPassword)
	if err := f.access.ResetPassword(ctx, f.base.admin, session, f.base.actor.ID, replacementPassword, ticket); err != nil {
		t.Fatal(err)
	}
	actor, newToken, err := f.auth.Authenticate(ctx, f.base.actor.Username, replacementPassword)
	if err != nil || newToken == f.base.token {
		t.Fatal("could not establish a separate real owner login", err)
	}
	clear(f.download(t, actor, newToken, f.base.conversation))
	data, err := f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
	if !errors.Is(err, authz.ErrDenied) || len(data) != 0 {
		t.Fatal("download revived the credential operation's revoked original login")
	}
	if err := f.auth.RevokeSession(ctx, newToken); err != nil {
		t.Fatal(err)
	}
	data, err = f.base.execution.CredentialArtifact(ctx, actor, newToken, f.base.conversation, f.operation)
	if !errors.Is(err, authz.ErrDenied) || len(data) != 0 {
		t.Fatal("download accepted a revoked replacement login")
	}
}

func TestExecutionCredentialArtifactRejectsWrongConversationActionAndArchive(t *testing.T) {
	f := newCredentialBoundaryFixture(t)
	ctx := context.Background()
	conversation := f.base.ids.NewID()
	if _, err := f.base.db.Exec(`INSERT INTO ai_conversations(id,user_id,model_id,model_version,title,tool_version)
SELECT $1,user_id,model_id,model_version,'another owned conversation',tool_version FROM ai_conversations WHERE id=$2`, conversation, f.base.conversation); err != nil {
		t.Fatal(err)
	}
	data, err := f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, conversation, f.operation)
	if !errors.Is(err, authz.ErrNotFound) || len(data) != 0 {
		t.Fatal("another owned conversation could reuse the credential reference")
	}
	for _, action := range []string{"create_local_database_account", "execute_sql", "read_file"} {
		if _, err := f.base.db.Exec("UPDATE execution_operations SET action=$2 WHERE id=$1", f.operation, action); err != nil {
			t.Fatal(err)
		}
		data, err := f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
		if !errors.Is(err, authz.ErrNotFound) || len(data) != 0 {
			t.Fatalf("legacy or unrelated action %q exposed a credential receipt", action)
		}
	}
	if _, err := f.base.db.Exec("UPDATE execution_operations SET action='execute_shell' WHERE id=$1", f.operation); err != nil {
		t.Fatal(err)
	}
	var originalRequest []byte
	if err := f.base.db.QueryRow("SELECT encrypted_request FROM execution_operations WHERE id=$1", f.operation).Scan(&originalRequest); err != nil {
		t.Fatal(err)
	}
	plain, err := f.base.vault.Open(fmt.Sprintf("execution-operation:%d", f.operation), originalRequest)
	if err != nil {
		t.Fatal(err)
	}
	var ordinary map[string]any
	if json.Unmarshal(plain, &ordinary) != nil {
		t.Fatal("invalid test operation envelope")
	}
	clear(plain)
	ordinary["request"].(map[string]any)["private_output"] = false
	plain, err = json.Marshal(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.base.db.Exec("UPDATE execution_operations SET encrypted_request=$2 WHERE id=$1", f.operation,
		f.base.vault.Seal(fmt.Sprintf("execution-operation:%d", f.operation), plain)); err != nil {
		t.Fatal(err)
	}
	clear(plain)
	data, err = f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
	if err == nil || len(data) != 0 {
		t.Fatal("ordinary Shell output became a private credential download")
	}
	if _, err := f.base.db.Exec("UPDATE execution_operations SET encrypted_request=$2 WHERE id=$1", f.operation, originalRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := f.base.db.Exec("UPDATE ai_conversations SET archived=true WHERE id=$1", f.base.conversation); err != nil {
		t.Fatal(err)
	}
	data, err = f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
	if !errors.Is(err, authz.ErrNotFound) || len(data) != 0 {
		t.Fatal("archived conversation retained a downloadable private credential")
	}
}

func TestExecutionCredentialArtifactWithoutOutputReturnsHumanOnlyRecoverySecret(t *testing.T) {
	f := newCredentialBoundaryFixture(t)
	private, err := json.Marshal(map[string]any{"private_credential": map[string]any{"secret": []byte(f.password)}})
	if err != nil {
		t.Fatal(err)
	}
	defer clear(private)
	if _, err := f.base.db.Exec("UPDATE execution_operations SET encrypted_result=$2 WHERE id=$1", f.operation,
		f.base.vault.Seal(fmt.Sprintf("execution-result:%d", f.operation), private)); err != nil {
		t.Fatal(err)
	}
	data, err := f.base.execution.CredentialArtifact(context.Background(), f.base.actor, f.base.token, f.base.conversation, f.operation)
	if err != nil || string(data) != "Generated secret: "+f.password+"\n" {
		t.Fatal("human-only recovery download lost the generated value", err)
	}
	clear(data)
}

func TestExecutionCredentialArtifactRetainsRecoveryValueOnlyForTerminalReceipts(t *testing.T) {
	f := newCredentialBoundaryFixture(t)
	ctx := context.Background()
	for _, status := range []string{"completed", "failed", "unknown"} {
		if _, err := f.base.db.Exec("UPDATE execution_operations SET status=$2 WHERE id=$1", f.operation, status); err != nil {
			t.Fatal(err)
		}
		clear(f.download(t, f.base.actor, f.base.token, f.base.conversation))
	}
	for _, status := range []string{"prepared", "running", "cancelled"} {
		if _, err := f.base.db.Exec("UPDATE execution_operations SET status=$2 WHERE id=$1", f.operation, status); err != nil {
			t.Fatal(err)
		}
		data, err := f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
		if !errors.Is(err, authz.ErrNotFound) || len(data) != 0 {
			t.Fatalf("nonterminal or cancelled receipt %q exposed private material", status)
		}
	}
}

func TestExecutionCredentialArtifactRejectsCorruptValueAndUnavailableAudit(t *testing.T) {
	f := newCredentialBoundaryFixture(t)
	ctx := context.Background()
	var original []byte
	if err := f.base.db.QueryRow("SELECT encrypted_result FROM execution_operations WHERE id=$1", f.operation).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		`{}`, `{"private_credential":{"secret":"","content":""}}`,
		`{"private_credential":{"secret":123,"content":""}}`,
		`{"private_credential":{"username":"old-account","password":"legacy-shape"}}`,
	} {
		if _, err := f.base.db.Exec("UPDATE execution_operations SET encrypted_result=$2 WHERE id=$1", f.operation,
			f.base.vault.Seal(fmt.Sprintf("execution-result:%d", f.operation), []byte(value))); err != nil {
			t.Fatal(err)
		}
		data, err := f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
		if err == nil || len(data) != 0 {
			t.Fatal("invalid private receipt exposed credential bytes")
		}
	}
	corrupt := append([]byte(nil), original...)
	corrupt[len(corrupt)-1] ^= 1
	if _, err := f.base.db.Exec("UPDATE execution_operations SET encrypted_result=$2 WHERE id=$1", f.operation, corrupt); err != nil {
		t.Fatal(err)
	}
	data, err := f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
	if err == nil || len(data) != 0 {
		t.Fatal("tampered ciphertext exposed credential bytes")
	}
	if _, err := f.base.db.Exec("UPDATE execution_operations SET encrypted_result=$2 WHERE id=$1", f.operation, original); err != nil {
		t.Fatal(err)
	}
	if _, err := f.base.db.Exec(`CREATE FUNCTION deny_credential_download_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.action='execution.credential.download' THEN RAISE EXCEPTION 'credential audit unavailable'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER deny_credential_download_audit BEFORE INSERT ON audit_logs
FOR EACH ROW EXECUTE FUNCTION deny_credential_download_audit()`); err != nil {
		t.Fatal(err)
	}
	data, err = f.base.execution.CredentialArtifact(ctx, f.base.actor, f.base.token, f.base.conversation, f.operation)
	if err == nil || len(data) != 0 {
		t.Fatal("credential was returned without a durable download audit")
	}
}
