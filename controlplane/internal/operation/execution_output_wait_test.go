package operation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

type executionOutputRead struct {
	outcome ExecutionOutcome
	err     error
}

func startOutputRead(ctx context.Context, f *executionProgressFixture) <-chan executionOutputRead {
	result := make(chan executionOutputRead, 1)
	go func() {
		outcome, err := f.service.Execute(ctx, f.actor, f.token, 8, 0, "get_execution_output", json.RawMessage(`{"execution_id":"41"}`), nil)
		result <- executionOutputRead{outcome: outcome, err: err}
	}()
	return result
}

func waitForOutputReadAudit(t *testing.T, f *executionProgressFixture) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='execution.output.read'").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("output reader did not reach authorized audit boundary")
		}
		time.Sleep(time.Millisecond)
	}
}

// PostgreSQL authenticates, authorizes, audits and stores the final operation;
// the already-owned job is controlled here without starting a remote command.
func TestExecutionOutputWaitsForTerminalDespiteNewLogs(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	read := startOutputRead(ctx, f)
	waitForOutputReadAudit(t, f)
	f.job.mu.Lock()
	f.job.result.Stdout, f.job.result.Stderr = "new foreground output", "new diagnostic"
	f.job.mu.Unlock()
	select {
	case got := <-read:
		t.Fatalf("log change ended the model's completion wait: %s %v", got.outcome.Data, got.err)
	case <-time.After(50 * time.Millisecond):
	}
	f.service.finishShellExecution(f.job, execution.Result{Sequence: 1, Stdout: "final output", ExitCode: 0, OutcomeKnown: true, StatePreserved: true}, false, nil)
	select {
	case got := <-read:
		if got.err != nil {
			t.Fatal(got.err)
		}
		var result struct {
			Status  string           `json:"status"`
			Running bool             `json:"running"`
			Result  execution.Result `json:"result"`
		}
		if err := json.Unmarshal(got.outcome.Data, &result); err != nil || result.Status != "completed" || result.Running || !result.Result.OutcomeKnown || result.Result.Stdout != "final output" {
			t.Fatalf("completion wait returned an inconsistent fact: %s %v", got.outcome.Data, err)
		}
		var stored string
		if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=41").Scan(&stored); err != nil || stored != result.Status {
			t.Fatal("reader returned before the final ledger fact", err)
		}
	case <-ctx.Done():
		t.Fatal("reader did not return when the original job completed")
	}
}

func TestExecutionOutputDeadlineReturnsCurrentRunningSnapshot(t *testing.T) {
	f := newExecutionProgressFixture(t)
	if shellForegroundWait != 5*time.Minute {
		t.Fatal("output wait must use the five minute foreground budget")
	}
	start := time.Now()
	view, err := f.service.waitExecutionOutput(context.Background(), f.actor, f.token, 8, f.job.binding, f.job, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Running bool             `json:"running"`
		Result  execution.Result `json:"result"`
	}
	if err := json.Unmarshal(view.Result, &result); err != nil || !result.Running || result.Result.Stdout != "fresh foreground output" || result.Result.OutcomeKnown {
		t.Fatalf("deadline lost the current running snapshot: %s %v", view.Result, err)
	}
	if time.Since(start) < 20*time.Millisecond || time.Since(start) > time.Second || f.job.ctx.Err() != nil || !f.job.active || f.job.background {
		t.Fatal("output deadline changed execution lifetime or background ownership")
	}
}

func TestExecutionOutputCancelledReaderLeavesOriginalJobRunning(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	read := startOutputRead(ctx, f)
	waitForOutputReadAudit(t, f)
	cancel()
	select {
	case got := <-read:
		if !errors.Is(got.err, context.Canceled) || len(got.outcome.Data) != 0 {
			t.Fatalf("cancelled observer returned %s %v", got.outcome.Data, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled observer remained blocked")
	}
	if f.job.ctx.Err() != nil || !f.job.isActive() || f.job.background {
		t.Fatal("observer cancellation cancelled or transferred the owned job")
	}
	f.service.finishShellExecution(f.job, execution.Result{Sequence: 1, ExitCode: 0, OutcomeKnown: true, StatePreserved: true}, false, nil)
	var stored string
	if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=41").Scan(&stored); err != nil || stored != "completed" {
		t.Fatal("original job could not finish after observer cancellation", err)
	}
}

func TestExecutionOutputWaitRejectsRevokedResource(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	read := startOutputRead(ctx, f)
	waitForOutputReadAudit(t, f)
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE host_id=7 AND user_id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-read:
		if !errors.Is(got.err, authz.ErrDenied) || len(got.outcome.Data) != 0 {
			t.Fatalf("revoked reader obtained output: %s %v", got.outcome.Data, got.err)
		}
	case <-ctx.Done():
		t.Fatal("output wait did not recheck the resource grant")
	}
}

func TestExecutionOutputWaitReturnsStopFactWithoutLateCallback(t *testing.T) {
	f := newExecutionProgressFixture(t)
	f.job.background = true
	completed := make(chan struct{}, 1)
	f.service.WithCompletionHandler(func(_ *auth.User, _ string, _ idgen.ID, _ BackgroundExecutionView) {
		completed <- struct{}{}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	read := startOutputRead(ctx, f)
	waitForOutputReadAudit(t, f)
	if err := f.service.CancelConversationExecutions(ctx, f.actor, f.token, 8); err != nil {
		t.Fatal(err)
	}
	f.service.finishShellExecution(f.job, execution.Result{Sequence: 1, ExitCode: -1}, true, context.Canceled)
	select {
	case got := <-read:
		var fact struct {
			Status    string `json:"status"`
			Cancelled bool   `json:"cancelled"`
		}
		if json.Unmarshal(got.outcome.Data, &fact) != nil || got.err != nil || fact.Status != "cancelled" || !fact.Cancelled || !got.outcome.Failed {
			t.Fatalf("Stop fact changed during output wait: %s %v", got.outcome.Data, got.err)
		}
	case <-ctx.Done():
		t.Fatal("output reader did not observe the confirmed Stop")
	}
	select {
	case <-completed:
		t.Fatal("stopped output wait revived a completion callback")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestExecutionOutputRereadsLedgerAfterCompletionRemovesJob(t *testing.T) {
	f := newExecutionProgressFixture(t)
	const lockID = 790041
	if _, err := f.db.Exec(fmt.Sprintf(`CREATE FUNCTION pause_output_reader() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.action='execution.output.read' THEN PERFORM pg_advisory_xact_lock(%d); END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER pause_output_reader BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION pause_output_reader()`, lockID)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := f.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lockID); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", lockID)
	read := startOutputRead(ctx, f)
	for {
		var blocked bool
		if err := f.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND objid=$1 AND NOT granted)", lockID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("reader never reached the completion race window")
		}
		time.Sleep(time.Millisecond)
	}
	f.service.finishShellExecution(f.job, execution.Result{Sequence: 1, Stdout: "committed before lookup", ExitCode: 0, OutcomeKnown: true, StatePreserved: true}, false, nil)
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", lockID); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-read:
		var result struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(got.outcome.Data, &result) != nil || got.err != nil || result.Status != "completed" {
			t.Fatalf("completion race returned the obsolete running ledger: %s %v", got.outcome.Data, got.err)
		}
	case <-ctx.Done():
		t.Fatal("reader failed after releasing the audit race window")
	}
}
