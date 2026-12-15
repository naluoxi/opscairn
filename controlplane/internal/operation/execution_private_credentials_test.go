package operation

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
)

func privatePayloadFixture(t *testing.T) (*ExecutionService, *shellExecutionJob) {
	t.Helper()
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	private, _ := json.Marshal(privateExecutionCredential{Secret: []byte("private-test-generated-secret")})
	defer clear(private)
	return &ExecutionService{vault: vault}, &shellExecutionJob{id: 42, request: ExecutionRequest{PrivateOutput: true},
		privateCipher: vault.Seal("execution-private:42", private)}
}

func TestPrivateJobPayloadRetainsOnlyEncryptedTransientState(t *testing.T) {
	service, job := privatePayloadFixture(t)
	secret, err := service.privateShellSecret(job)
	if err != nil || string(secret) != "private-test-generated-secret" {
		t.Fatal("worker could not resolve its own Vault-bound secret", err)
	}
	clear(secret)
	const content = "Private command result\nSecret: private-test-generated-secret\n"
	stored, err := service.privateJobStoredPayload(job, json.RawMessage(`{"status":"completed","result":{"stdout":"","stderr":""}}`), []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	defer clear(stored)
	public := currentResultVersion.project(stored, true)
	if bytes.Contains(public, []byte("private_credential")) || bytes.Contains(public, []byte(content)) ||
		bytes.Contains(public, []byte(base64.StdEncoding.EncodeToString([]byte(content)))) || bytes.Contains(public, []byte("private-test-generated-secret")) {
		t.Fatal("model/progress boundary retained private bytes or their base64 envelope")
	}
	if !bytes.Contains(public, []byte("credential_artifact")) {
		t.Fatal("safe artifact reference was removed with its private contents")
	}
	if bytes.Contains(job.privateCipher, []byte(content)) || bytes.Contains(job.privateCipher, []byte("private-test-generated-secret")) {
		t.Fatal("live job retained a plaintext secret or artifact")
	}
	// A later progress snapshot cannot overwrite a retained terminal artifact.
	stored, err = service.privateJobStoredPayload(job, json.RawMessage(`{"status":"running"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Private privateExecutionCredential `json:"private_credential"`
	}
	if json.Unmarshal(stored, &result) != nil || string(result.Private.Content) != content || string(result.Private.Secret) != "private-test-generated-secret" {
		t.Fatal("public progress persistence discarded the retained private recovery envelope")
	}
	result.Private.clear()
	clear(stored)
}

func TestPrivateJobConcurrentProgressCannotEraseArtifact(t *testing.T) {
	service, job := privatePayloadFixture(t)
	var workers sync.WaitGroup
	for index := 0; index < 16; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			stored, err := service.privateJobStoredPayload(job, json.RawMessage(`{"status":"running"}`), nil)
			if err != nil {
				t.Error(err)
			}
			clear(stored)
		}()
	}
	stored, err := service.privateJobStoredPayload(job, json.RawMessage(`{"status":"completed"}`), []byte("retained private result"))
	if err != nil {
		t.Fatal(err)
	}
	clear(stored)
	workers.Wait()
	stored, err = service.privateJobStoredPayload(job, json.RawMessage(`{"status":"completed"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(stored)
	var result struct {
		Private privateExecutionCredential `json:"private_credential"`
	}
	if json.Unmarshal(stored, &result) != nil || string(result.Private.Content) != "retained private result" {
		t.Fatal("a simultaneous public progress snapshot erased the artifact")
	}
	result.Private.clear()
}

func TestPrivateJobOutputLimitDoesNotDiscardRecoverySecret(t *testing.T) {
	service, job := privatePayloadFixture(t)
	before := append([]byte(nil), job.privateCipher...)
	stored, err := service.privateJobStoredPayload(job, json.RawMessage(`{"status":"unknown"}`), []byte(strings.Repeat("x", maxPrivateArtifactBytes+1)))
	if ExecutionErrorCode(err) != "private_output_limit" || stored != nil || !bytes.Equal(before, job.privateCipher) {
		t.Fatal("oversized private output changed the durable recovery secret")
	}
	job.privateCipher = service.vault.Seal("execution-private:wrong-operation", []byte(`{"secret":"c2VjcmV0"}`))
	if value, err := service.privateShellSecret(job); err == nil || len(value) != 0 {
		t.Fatal("a private envelope was moved between operation identities")
	}
}

func TestPrivateRuntimeReferenceFollowsTheSelectedApprovalMode(t *testing.T) {
	binding := executionBinding{ExecutionSessionView: ExecutionSessionView{CWD: "/root"}}
	request := ExecutionRequest{PrivateOutput: true, Command: `printf 'Password: %s\n' "$OPSCAIRN_GENERATED_SECRET" >&3`}
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		risk := executionRisk(mode, "execute_shell", request, binding)
		if risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || reviewEligible(mode, risk) != (mode == ApproveForMe) {
			t.Errorf("runtime secret reference changed %s routing: %+v", mode, risk)
		}
	}
	request.Command = `mkfs.ext4 /dev/test-volume; printf '%s' "$OPSCAIRN_GENERATED_SECRET" >&3`
	if risk := executionRisk(ApproveForMe, "execute_shell", request, binding); !risk.Mandatory || reviewPurpose(risk) != "advice" {
		t.Fatal("private delivery bypassed an actual high-risk effect", risk)
	}
}

func TestPublicExecutionResultSeparatesLedgerAndBusinessFields(t *testing.T) {
	raw := []byte(`{"private_credential":{"content":"private-bytes"},"file_snapshot":{"content":"snapshot-bytes"},"result":{"rows":[[{"private_credential":"business","file_snapshot":42}]]},"credential_artifact":{"id":"42"}}`)
	got := currentResultVersion.project(raw, false)
	clear(raw)
	want := `{"credential_artifact":{"id":"42"},"result":{"rows":[[{"private_credential":"business","file_snapshot":42}]]}}`
	if string(got) != want {
		t.Fatalf("unexpected public projection: %s", got)
	}
	for _, malformed := range []string{"null", "[]", `{"private_credential":`, `{}{}`} {
		for _, version := range []resultVersion{0, currentResultVersion} {
			if string(version.project([]byte(malformed), false)) != `{"error":"invalid_execution_result"}` {
				t.Fatal("accepted invalid execution envelope")
			}
		}
	}
}

func TestPrivateShellReviewsPublicBusinessData(t *testing.T) {
	for _, command := range []string{
		`psql <<'SQL'
INSERT INTO smoke VALUES (2, '{"password":"phase8-public","meta":{"ok":false,"value":null}}');
SQL`,
		`printf '{"password":"%s"}' "$OPSCAIRN_GENERATED_SECRET" >&3`,
		`PGPASSWORD="$OPSCAIRN_PASSWORD" psql -U "$OPSCAIRN_USERNAME" -c 'SELECT 1'`,
		`find /data -name '*mysql*' -printf '%p\n'`,
	} {
		for _, external := range []bool{false, true} {
			request := ExecutionRequest{PrivateOutput: true, Command: command}
			if external {
				request.InputRef = 42
				request.InputPurpose = "Test account"
				request.Description = "Check TOKEN=fixture"
			}
			input := ReviewInput{Action: "execute_shell", Request: request}
			if requiresSecretChannel(input.Action, request) || !safeReviewInput(input) {
				t.Errorf("public command blocked before approval (ref %d): %s", request.InputRef, command)
			}
		}
	}
}
