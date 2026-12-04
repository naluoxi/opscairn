package operation

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

func privateProgressFixture(t *testing.T) *executionProgressFixture {
	t.Helper()
	f := newExecutionProgressFixture(t)
	f.job.request.Command, f.job.request.PrivateOutput = `printf '%s' "$OPSCAIRN_GENERATED_SECRET" >&3`, true
	f.job.result.Stdout, f.job.result.Stderr = "", ""
	var err error
	f.job.privateCipher, err = f.service.preparePrivateShell(context.Background(), f.actor, f.token, 8, 41, f.job.request, f.job.binding)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := json.Marshal(sealedExecution{Action: "execute_shell", Request: f.job.request, Binding: f.job.binding})
	if _, err := f.db.Exec("UPDATE execution_operations SET encrypted_request=$1 WHERE id=41", f.vault.Seal(operationAAD(41), sealed)); err != nil {
		t.Fatal(err)
	}
	return f
}

// This exercises the real PostgreSQL/Vault/background output boundary with an
// already-owned job. Agent process execution has separate root/Linux tests.
func TestPrivateExecutionProgressAndFinishPreserveEncryptedCredential(t *testing.T) {
	f := privateProgressFixture(t)
	secret, err := f.service.privateShellSecret(f.job)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(secret)
	if len(secret) < 32 {
		t.Fatal("private command did not receive a generated recovery value")
	}
	beforeSequence := f.job.item.binding.Sequence
	view, err := f.service.waitShellExecutionFor(context.Background(), f.job, time.Millisecond)
	if err != nil || !bytes.Contains(view.Data, []byte(`"running":true`)) || bytes.Contains(view.Data, secret) {
		t.Fatal("private foreground wait exposed data or failed to retain the running job", err)
	}
	artifact := append([]byte("Account: test-account\nGenerated secret: "), secret...)
	defer clear(artifact)
	f.service.finishShellExecution(f.job, execution.Result{Sequence: beforeSequence, ExitCode: 0,
		CWD: "/tmp", OutcomeKnown: true, StatePreserved: true}, false, nil, artifact)
	terminal := f.job.snapshot()
	if terminal.Status != "completed" || bytes.Contains(terminal.Result, secret) || bytes.Contains(terminal.Result, []byte("private_credential")) {
		t.Fatal("private terminal snapshot exposed its recovery value or lost completion")
	}
	if f.job.item.binding.Sequence != beforeSequence || f.job.item.binding.State != "active" {
		t.Fatal("private child changed the parent Shell sequence or state")
	}
	data, err := f.service.CredentialArtifact(context.Background(), f.actor, f.token, 8, 41)
	if err != nil || !bytes.Equal(data, artifact) {
		clear(data)
		t.Fatal("private terminal storage lost its exact user-only attachment", err)
	}
	clear(data)
	// A late progress snapshot must not replace the completed encrypted artifact.
	f.service.persistJobSnapshot(f.job, json.RawMessage(`{"status":"running","running":true}`))
	data, err = f.service.CredentialArtifact(context.Background(), f.actor, f.token, 8, 41)
	if err != nil || !bytes.Equal(data, artifact) {
		clear(data)
		t.Fatal("late public progress erased a completed private receipt", err)
	}
	clear(data)
}

func TestPrivateUnknownResultRetainsRecoveryWithoutInvalidatingParent(t *testing.T) {
	f := privateProgressFixture(t)
	beforeSequence := f.job.item.binding.Sequence
	f.service.finishShellExecution(f.job, execution.Result{Sequence: beforeSequence, ExitCode: -1,
		CWD: "/tmp", StatePreserved: true}, false, ErrOutcomeUnknown)
	if f.job.status != "unknown" || f.job.item.binding.State != "active" || f.job.item.binding.Sequence != beforeSequence {
		t.Fatal("uncertain independent child result altered the continuing parent Shell")
	}
	data, err := f.service.CredentialArtifact(context.Background(), f.actor, f.token, 8, 41)
	if err != nil || !bytes.HasPrefix(data, []byte("Generated secret: ")) {
		clear(data)
		t.Fatal("uncertain private effect discarded the durable human recovery value", err)
	}
	clear(data)
	public := f.job.snapshot()
	if bytes.Contains(public.Result, []byte("private_credential")) || !bytes.Contains(public.Result, []byte("credential_artifact")) {
		t.Fatal("unknown private result lost its safe public download reference")
	}
}
