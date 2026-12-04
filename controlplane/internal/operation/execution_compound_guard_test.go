package operation

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
)

// The shell guard itself is exercised with a real /bin/sh in the independent
// tests. These use real PostgreSQL/auth to check how its retained result reaches
// the execution ledger and the model, without launching a replacement Agent.
func TestExecutionCompoundGuardFailurePersistsThroughTerminalReads(t *testing.T) {
	for _, truncated := range []bool{false, true} {
		name := "denied"
		if truncated {
			name = "truncated"
		}
		t.Run(name, func(t *testing.T) {
			f := newExecutionProgressFixture(t)
			f.job.guarded, f.job.guardedCompound = "compiled-dispatch", true
			result := execution.Result{Sequence: 1, ExitCode: 0, OutcomeKnown: true, StatePreserved: true, CWD: "/tmp", Stdout: "later successful pipeline", Truncated: truncated}
			if !truncated {
				result.Stderr = "\x1eopscairn-denied:protected_path\nordinary diagnostic\n"
			}
			f.service.finishShellExecution(f.job, result, false, nil)
			assertCompoundGuardLedgerFailure(t, f, truncated)
		})
	}
}

func TestExecutionCompoundGuardFailurePersistsAfterReconciliation(t *testing.T) {
	for _, truncated := range []bool{false, true} {
		name := "denied"
		if truncated {
			name = "truncated"
		}
		t.Run(name, func(t *testing.T) {
			f := newExecutionProgressFixture(t)
			original := f.job.binding
			original.Sequence = 0
			sealed, err := json.Marshal(sealedExecution{Action: "execute_shell", Request: f.job.request, Binding: original, DispatchCommand: "compiled-dispatch", IsolatedShell: true, GuardedCompound: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.Exec("UPDATE execution_operations SET status='unknown',encrypted_request=$2 WHERE id=$1", f.job.id, f.vault.Seal(operationAAD(f.job.id), sealed)); err != nil {
				t.Fatal(err)
			}
			f.service.mu.Lock()
			delete(f.service.jobs, f.job.id)
			f.service.mu.Unlock()
			result := execution.Result{Sequence: 1, ExitCode: 0, OutcomeKnown: true, StatePreserved: true, CWD: "/tmp", Truncated: truncated}
			if !truncated {
				result.Stderr = "\x1eopscairn-denied:protected_path\n"
			}
			if err := f.service.reconcileAgentOutcome(context.Background(), f.actor, f.job.binding, result, false); err != nil {
				t.Fatal(err)
			}
			assertCompoundGuardLedgerFailure(t, f, truncated)
		})
	}
}

func assertCompoundGuardLedgerFailure(t *testing.T, f *executionProgressFixture, truncated bool) {
	t.Helper()
	var status string
	if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=$1", f.job.id).Scan(&status); err != nil || status != "failed" {
		t.Fatal("successful final pipeline upgraded a guard failure in the ledger", status, err)
	}
	outcome, err := f.service.executionOutput(context.Background(), f.actor, f.token, f.job.conversation, ExecutionRequest{ExecutionID: f.job.id}, false)
	if err != nil || !outcome.Failed || outcome.Stop {
		t.Fatal("terminal tool read did not preserve confirmed guard failure", outcome.Failed, outcome.Stop, err)
	}
	var payload struct {
		Status          string           `json:"status"`
		Code            string           `json:"code"`
		Denied          bool             `json:"denied"`
		GuardUnverified bool             `json:"guard_unverified"`
		Result          execution.Result `json:"result"`
	}
	if err := json.Unmarshal(outcome.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Status != "failed" || payload.Result.ExitCode != 0 || !payload.Result.OutcomeKnown {
		t.Fatalf("guard status fabricated or lost actual process facts: %s", outcome.Data)
	}
	if truncated && (!payload.GuardUnverified || payload.Denied || payload.Code != "shell_guard_unverified") ||
		!truncated && (!payload.Denied || payload.GuardUnverified || payload.Code != "protected_path") {
		t.Fatalf("known denial and unverified guard outcome were conflated: %s", outcome.Data)
	}
}
