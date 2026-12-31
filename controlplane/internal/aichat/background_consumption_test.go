package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// These tests exercise the real PostgreSQL notification ledger and the
// controlled provider endpoint. They do not validate a real vendor model.
func consumedExecutionResult(t *testing.T, view operation.BackgroundExecutionView, status string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"execution_id": view.ExecutionID, "running": false, "status": status,
		"result": map[string]any{"outcome_known": status == "completed", "stdout": "original-completion-fact"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func finishConsumptionUserTurn(t *testing.T, fixture *backgroundFixture, run *Run) {
	t.Helper()
	finished := make(chan Turn, 1)
	go func() { finished <- run.Execute(func(Event) error { return nil }) }()
	request := fixture.next(t)
	close(request.release)
	select {
	case turn := <-finished:
		if turn.Status != "completed" || turn.Source != "user" {
			t.Fatalf("original user turn did not complete: %+v", turn)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("original user turn did not finish")
	}
}

func assertConsumedExecution(t *testing.T, fixture *backgroundFixture, execution, turn idgen.ID) {
	t.Helper()
	var status string
	var consumedBy idgen.ID
	if err := fixture.db.QueryRow("SELECT status,turn_id FROM ai_execution_notifications WHERE execution_id=$1", execution).Scan(&status, &consumedBy); err != nil || status != "delivered" || consumedBy != turn {
		t.Fatalf("terminal result was not consumed by its original turn: status=%s turn=%d error=%v", status, consumedBy, err)
	}
}

func TestBackgroundConsumptionBeforeLateCallbackAvoidsWake(t *testing.T) {
	fixture := newBackgroundFixture(t)
	run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Read the authorized execution's result")
	if err != nil {
		t.Fatal(err)
	}
	view := fixture.completion(t)
	if err := run.acknowledgeExecutionResult(consumedExecutionResult(t, view, "completed")); err != nil {
		t.Fatal(err)
	}
	assertConsumedExecution(t, fixture, view.ExecutionID, run.turn.ID)
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	finishConsumptionUserTurn(t, fixture, run)
	fixture.waitIdle(t)
	if fixture.calls.Load() != 1 {
		t.Fatalf("already consumed completion caused another provider request: %d", fixture.calls.Load())
	}
	turns, err := fixture.service.Turns(context.Background(), fixture.actor, fixture.conversation)
	if err != nil || len(turns) != 1 {
		t.Fatalf("late callback added a duplicate turn: turns=%d error=%v", len(turns), err)
	}
}

func TestBackgroundConsumptionAfterQueuedCallbackAvoidsWake(t *testing.T) {
	fixture := newBackgroundFixture(t)
	run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Read the authorized execution's result")
	if err != nil {
		t.Fatal(err)
	}
	view := fixture.completion(t)
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	var pending int
	if err := fixture.db.QueryRow("SELECT count(*) FROM ai_execution_notifications WHERE execution_id=$1 AND status='pending'", view.ExecutionID).Scan(&pending); err != nil || pending != 1 {
		t.Fatal("callback was not queued behind the original turn", err)
	}
	if err := run.acknowledgeExecutionResult(consumedExecutionResult(t, view, "completed")); err != nil {
		t.Fatal(err)
	}
	finishConsumptionUserTurn(t, fixture, run)
	fixture.waitIdle(t)
	assertConsumedExecution(t, fixture, view.ExecutionID, run.turn.ID)
	if fixture.calls.Load() != 1 {
		t.Fatalf("queued completion ignored active consumption: %d requests", fixture.calls.Load())
	}
}

func TestBackgroundConsumptionUnknownRunningSnapshotKeepsCompletion(t *testing.T) {
	fixture := newBackgroundFixture(t)
	run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Inspect the original execution without retrying it")
	if err != nil {
		t.Fatal(err)
	}
	view := fixture.completion(t)
	if _, err := fixture.db.Exec("UPDATE execution_operations SET status='running',finished_at=NULL WHERE id=$1", view.ExecutionID); err != nil {
		t.Fatal(err)
	}
	if err := run.trackBackgroundExecution(consumedExecutionResult(t, view, "unknown")); err != nil {
		t.Fatal(err)
	}
	if err := run.acknowledgeExecutionResult(consumedExecutionResult(t, view, "unknown")); err != nil {
		t.Fatal(err)
	}
	var notifications int
	if err := fixture.db.QueryRow("SELECT count(*) FROM ai_execution_notifications WHERE execution_id=$1 AND status='delivered'", view.ExecutionID).Scan(&notifications); err != nil || notifications != 0 {
		t.Fatalf("a running operation's unknown snapshot consumed its future completion: count=%d error=%v", notifications, err)
	}
	assertBackgroundNotification(t, fixture, view.ExecutionID, "waiting")
	finishConsumptionUserTurn(t, fixture, run)
	if _, err := fixture.db.Exec("UPDATE execution_operations SET status='completed',finished_at=now() WHERE id=$1", view.ExecutionID); err != nil {
		t.Fatal(err)
	}
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	completionRequest := fixture.next(t)
	close(completionRequest.release)
	fixture.waitIdle(t)
	if fixture.calls.Load() != 2 {
		t.Fatalf("actual completion did not cause one continuation: %d requests", fixture.calls.Load())
	}
	turns, err := fixture.service.Turns(context.Background(), fixture.actor, fixture.conversation)
	if err != nil || len(turns) != 2 || turns[1].Source != "execution" || turns[1].TriggerExecutionID != view.ExecutionID {
		t.Fatalf("future completion lost its source/identity: turns=%+v error=%v", turns, err)
	}
}

func TestBackgroundConsumptionStaleUnknownDoesNotConsumeCompletedLedger(t *testing.T) {
	fixture := newBackgroundFixture(t)
	run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Inspect the uncertain original execution")
	if err != nil {
		t.Fatal(err)
	}
	view := fixture.completion(t)
	// The backend observed unknown, but the command completed before that
	// snapshot reached this model turn. Only a matching terminal fact consumes.
	unknown := consumedExecutionResult(t, view, "unknown")
	if err := run.trackBackgroundExecution(unknown); err != nil {
		t.Fatal(err)
	}
	if err := run.acknowledgeExecutionResult(unknown); err != nil {
		t.Fatal(err)
	}
	assertBackgroundNotification(t, fixture, view.ExecutionID, "waiting")
	finishConsumptionUserTurn(t, fixture, run)
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	request := fixture.next(t)
	close(request.release)
	fixture.waitIdle(t)
	if fixture.calls.Load() != 2 {
		t.Fatal("stale unknown snapshot swallowed the actual completion")
	}
}

func TestBackgroundConsumptionStopTombstoneRejectsLateCallbackAfterNewUser(t *testing.T) {
	fixture := newBackgroundFixture(t)
	first, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Original authorized task")
	if err != nil {
		t.Fatal(err)
	}
	// The execution has completed, but its selected completion handler has not
	// yet written a notification. It is no longer an active Operation job.
	view := fixture.completion(t)
	finishConsumptionUserTurn(t, fixture, first)
	if err := fixture.service.Stop(context.Background(), fixture.actor, fixture.conversation, fixture.token); err != nil {
		t.Fatal(err)
	}
	second, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "New genuine user input")
	if err != nil {
		t.Fatal(err)
	}
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	finishConsumptionUserTurn(t, fixture, second)
	fixture.waitIdle(t)
	if fixture.calls.Load() != 2 {
		t.Fatalf("pre-Stop completion woke another provider request after a new user turn: %d", fixture.calls.Load())
	}
	var status string
	if err := fixture.db.QueryRow("SELECT status FROM ai_execution_notifications WHERE execution_id=$1", view.ExecutionID).Scan(&status); err != nil || status != "cancelled" {
		t.Fatalf("Stop lost its persistent cancellation tombstone: status=%s error=%v", status, err)
	}
	turns, err := fixture.service.Turns(context.Background(), fixture.actor, fixture.conversation)
	if err != nil || len(turns) != 2 || turns[0].Source != "user" || turns[1].Source != "user" {
		t.Fatalf("old completion became a new automatic turn: turns=%+v error=%v", turns, err)
	}
}

func runningExecutionResult(t *testing.T, view operation.BackgroundExecutionView) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"execution_id": view.ExecutionID, "running": true, "status": "running"})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertBackgroundNotification(t *testing.T, fixture *backgroundFixture, id idgen.ID, expected string) {
	t.Helper()
	var actual string
	if err := fixture.db.QueryRow("SELECT status FROM ai_execution_notifications WHERE execution_id=$1", id).Scan(&actual); err != nil || actual != expected {
		t.Fatalf("notification state=%s expected=%s error=%v", actual, expected, err)
	}
}

func TestBackgroundWaitingKeepsCompletedExecutionVisibleBeforeCallback(t *testing.T) {
	for _, statusAtObservation := range []string{"running", "completed"} {
		t.Run(statusAtObservation, func(t *testing.T) {
			fixture := newBackgroundFixture(t)
			run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Keep the original execution under observation")
			if err != nil {
				t.Fatal(err)
			}
			view := fixture.completion(t)
			if _, err := fixture.db.Exec("UPDATE execution_operations SET status=$2 WHERE id=$1", view.ExecutionID, statusAtObservation); err != nil {
				t.Fatal(err)
			}
			// The running snapshot may already be stale by the time it reaches
			// the model continuation. Both orders must retain observation.
			if err := run.trackBackgroundExecution(runningExecutionResult(t, view)); err != nil {
				t.Fatal(err)
			}
			assertBackgroundNotification(t, fixture, view.ExecutionID, "waiting")
			finishConsumptionUserTurn(t, fixture, run)
			if _, err := fixture.db.Exec("UPDATE execution_operations SET status='completed',finished_at=now() WHERE id=$1", view.ExecutionID); err != nil {
				t.Fatal(err)
			}
			// Deliberately delay the completion callback after the operation is
			// terminal and the original model has ended. Polling must continue.
			turns, err := fixture.service.Turns(context.Background(), fixture.actor, fixture.conversation)
			if err != nil || len(turns) != 1 || !turns[0].BackgroundPending || fixture.calls.Load() != 1 {
				t.Fatalf("completion admission gap became invisible: turns=%+v calls=%d error=%v", turns, fixture.calls.Load(), err)
			}
			assertBackgroundNotification(t, fixture, view.ExecutionID, "waiting")
			fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
			request := fixture.next(t)
			if pending, err := fixture.service.backgroundPending(context.Background(), fixture.conversation); err != nil || !pending {
				t.Fatalf("automatic turn lost visibility after consuming waiting: pending=%v error=%v", pending, err)
			}
			close(request.release)
			fixture.waitIdle(t)
			if pending, err := fixture.service.backgroundPending(context.Background(), fixture.conversation); err != nil || pending || fixture.calls.Load() != 2 {
				t.Fatalf("finished continuation retained a false pending state: pending=%v calls=%d error=%v", pending, fixture.calls.Load(), err)
			}
		})
	}
}

func TestBackgroundWaitingDoesNotOverwriteExistingNotification(t *testing.T) {
	fixture := newBackgroundFixture(t)
	run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Observe existing execution state")
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"pending", "delivered", "cancelled"} {
		view := fixture.completion(t)
		if _, err := fixture.db.Exec("INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status) VALUES($1,$2,$3,$4)", view.ExecutionID, fixture.conversation, fixture.actor.ID, status); err != nil {
			t.Fatal(err)
		}
		if err := run.trackBackgroundExecution(runningExecutionResult(t, view)); err != nil {
			t.Fatal(err)
		}
		assertBackgroundNotification(t, fixture, view.ExecutionID, status)
	}
	finishConsumptionUserTurn(t, fixture, run)
}

func TestBackgroundWaitingCanBeConsumedOrStopped(t *testing.T) {
	for _, action := range []string{"consume", "stop"} {
		t.Run(action, func(t *testing.T) {
			fixture := newBackgroundFixture(t)
			run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Observe the original execution")
			if err != nil {
				t.Fatal(err)
			}
			view := fixture.completion(t)
			if err := run.trackBackgroundExecution(runningExecutionResult(t, view)); err != nil {
				t.Fatal(err)
			}
			if action == "consume" {
				if err := run.acknowledgeExecutionResult(consumedExecutionResult(t, view, "completed")); err != nil {
					t.Fatal(err)
				}
				assertConsumedExecution(t, fixture, view.ExecutionID, run.turn.ID)
				fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
				finishConsumptionUserTurn(t, fixture, run)
				fixture.waitIdle(t)
				if fixture.calls.Load() != 1 {
					t.Fatal("consumed waiting notification caused another model request")
				}
			} else {
				if err := fixture.service.Stop(context.Background(), fixture.actor, fixture.conversation, fixture.token); err != nil {
					t.Fatal(err)
				}
				assertBackgroundNotification(t, fixture, view.ExecutionID, "cancelled")
				if turn := run.Execute(func(Event) error { return nil }); turn.Status != "cancelled" {
					t.Fatal("Stop did not cancel the original user turn")
				}
			}
		})
	}
}

func TestBackgroundWaitingRecoverCancelsUndelivered(t *testing.T) {
	fixture := newBackgroundFixture(t)
	for _, status := range []string{"waiting", "pending"} {
		view := fixture.completion(t)
		if _, err := fixture.db.Exec("INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status) VALUES($1,$2,$3,$4)", view.ExecutionID, fixture.conversation, fixture.actor.ID, status); err != nil {
			t.Fatal(err)
		}
		if err := fixture.service.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		assertBackgroundNotification(t, fixture, view.ExecutionID, "cancelled")
	}
}

type backgroundResultTransport func(*http.Request) (*http.Response, error)

func (transport backgroundResultTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

type backgroundResultRegistry struct {
	toolRegistry
	result json.RawMessage
}

func (registry backgroundResultRegistry) Execute(context.Context, *auth.User, aitools.Call) (aitools.Outcome, error) {
	return aitools.Outcome{Data: registry.result}, nil
}

func TestBackgroundWaitingIgnoresExecutionShapedReadToolData(t *testing.T) {
	for _, running := range []bool{false, true} {
		fixture := newBackgroundFixture(t)
		view := fixture.completion(t)
		payload := consumedExecutionResult(t, view, "completed")
		if running {
			payload = runningExecutionResult(t, view)
		}
		fixture.service.tools = backgroundResultRegistry{toolRegistry: fixture.service.tools, result: payload}
		requests := 0
		// Controlled provider responses isolate the routing boundary. The real
		// auth and PostgreSQL ledgers remain in use; this is no vendor-model test.
		fixture.service.client = &http.Client{Transport: backgroundResultTransport(func(request *http.Request) (*http.Response, error) {
			requests++
			response := `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc-read","call_id":"read","name":"asset_list","arguments":"{}"}]}}` + "\n\n"
			if requests > 1 {
				response = `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Read data received."}]}]}}` + "\n\n"
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response)), Request: request}, nil
		})}
		run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Inspect authorized asset data")
		if err != nil {
			t.Fatal(err)
		}
		if turn := run.Execute(func(Event) error { return nil }); turn.Status != "completed" || requests != 2 {
			t.Fatalf("read routing fixture failed: status=%s requests=%d error=%s", turn.Status, requests, turn.Error)
		}
		var notifications int
		if err := fixture.db.QueryRow("SELECT count(*) FROM ai_execution_notifications WHERE execution_id=$1", view.ExecutionID).Scan(&notifications); err != nil || notifications != 0 {
			t.Fatalf("ordinary read data forged an execution notification: running=%v notifications=%d error=%v", running, notifications, err)
		}
	}
}

func TestBackgroundDeletionWaitsForExecutionAndNotification(t *testing.T) {
	for _, state := range []string{"running", "waiting", "pending"} {
		t.Run(state, func(t *testing.T) {
			fixture := newBackgroundFixture(t)
			view := fixture.completion(t)
			if state == "running" {
				if _, err := fixture.db.Exec("UPDATE execution_operations SET status='running',finished_at=NULL WHERE id=$1", view.ExecutionID); err != nil {
					t.Fatal(err)
				}
			} else if _, err := fixture.db.Exec("INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status) VALUES($1,$2,$3,$4)", view.ExecutionID, fixture.conversation, fixture.actor.ID, state); err != nil {
				t.Fatal(err)
			}
			if err := fixture.service.Delete(context.Background(), fixture.actor, fixture.conversation); !errors.Is(err, ErrBusy) {
				t.Fatalf("deletion orphaned unfinished state %s: %v", state, err)
			}
			var retained int
			if err := fixture.db.QueryRow("SELECT count(*) FROM execution_operations WHERE id=$1", view.ExecutionID).Scan(&retained); err != nil || retained != 1 {
				t.Fatal("original execution ledger was removed while unfinished", err)
			}
			if _, err := fixture.db.Exec("UPDATE execution_operations SET status='completed',finished_at=now() WHERE id=$1", view.ExecutionID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.db.Exec("UPDATE ai_execution_notifications SET status='delivered' WHERE execution_id=$1", view.ExecutionID); err != nil {
				t.Fatal(err)
			}
			if err := fixture.service.Delete(context.Background(), fixture.actor, fixture.conversation); err != nil {
				t.Fatal("finished, consumed conversation could not be deleted", err)
			}
		})
	}
}

func TestBackgroundDeletionSerializesWithExecutionAdmission(t *testing.T) {
	fixture := newBackgroundFixture(t)
	view := fixture.completion(t)
	tx, err := fixture.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var locked idgen.ID
	if err := tx.QueryRow("SELECT id FROM ai_conversations WHERE id=$1 FOR UPDATE", fixture.conversation).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	deleted := make(chan error, 1)
	go func() { deleted <- fixture.service.Delete(ctx, fixture.actor, fixture.conversation) }()
	select {
	case err := <-deleted:
		t.Fatalf("delete did not wait for the execution admission lock: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := tx.Exec("UPDATE execution_operations SET status='running',finished_at=NULL WHERE id=$1", view.ExecutionID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; !errors.Is(err, ErrBusy) {
		t.Fatalf("deletion missed the admitted running execution: %v", err)
	}
}

func installNotificationFailure(t *testing.T, fixture *backgroundFixture, once bool) {
	t.Helper()
	condition := "true"
	if once {
		condition = "nextval('notification_attempt')=1"
	}
	if _, err := fixture.db.Exec(`CREATE SEQUENCE notification_attempt;
CREATE FUNCTION fail_notification_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status='pending' AND ` + condition + ` THEN
    RAISE EXCEPTION 'controlled notification storage failure';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER notification_storage_failure BEFORE INSERT ON ai_execution_notifications
FOR EACH ROW EXECUTE FUNCTION fail_notification_insert()`); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundNotificationRetriesRealStorageFailure(t *testing.T) {
	fixture := newBackgroundFixture(t)
	run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Wait for the authorized completion")
	if err != nil {
		t.Fatal(err)
	}
	view := fixture.completion(t)
	if err := run.trackBackgroundExecution(runningExecutionResult(t, view)); err != nil {
		t.Fatal(err)
	}
	installNotificationFailure(t, fixture, true)
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	assertBackgroundNotification(t, fixture, view.ExecutionID, "waiting")
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var status string
		if err := fixture.db.QueryRow("SELECT status FROM ai_execution_notifications WHERE execution_id=$1", view.ExecutionID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "pending" {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatal("the failed notification transaction was not retried")
		}
	}
	finishConsumptionUserTurn(t, fixture, run)
	request := fixture.next(t)
	close(request.release)
	fixture.waitIdle(t)
	if fixture.calls.Load() != 2 {
		t.Fatalf("notification retry replayed or lost a model turn: requests=%d", fixture.calls.Load())
	}
	var attempts, operations int
	if err := fixture.db.QueryRow("SELECT last_value FROM notification_attempt").Scan(&attempts); err != nil || attempts != 2 {
		t.Fatalf("unexpected notification persistence attempts: %d %v", attempts, err)
	}
	if err := fixture.db.QueryRow("SELECT count(*) FROM execution_operations").Scan(&operations); err != nil || operations != 1 {
		t.Fatal("notification retry created another operation", err)
	}
}

func TestBackgroundNotificationRecoversExistingPendingWithoutReplay(t *testing.T) {
	fixture := newBackgroundFixture(t)
	run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Await the committed notification")
	if err != nil {
		t.Fatal(err)
	}
	view := fixture.completion(t)
	// This is the durable state after a successful COMMIT with a lost reply:
	// the pending row exists, but no runtime worker has claimed it yet.
	if _, err := fixture.db.Exec("INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status) VALUES($1,$2,$3,'pending')", view.ExecutionID, fixture.conversation, fixture.actor.ID); err != nil {
		t.Fatal(err)
	}
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	finishConsumptionUserTurn(t, fixture, run)
	request := fixture.next(t)
	fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
	close(request.release)
	fixture.waitIdle(t)
	if fixture.calls.Load() != 2 {
		t.Fatalf("existing pending notification was lost or replayed: requests=%d", fixture.calls.Load())
	}
}

func TestBackgroundNotificationRetryStopsOnStopAndClose(t *testing.T) {
	for _, action := range []string{"stop", "close", "revoke"} {
		t.Run(action, func(t *testing.T) {
			fixture := newBackgroundFixture(t)
			run, err := fixture.service.Start(context.Background(), fixture.actor, fixture.token, fixture.conversation, "Wait without replaying execution")
			if err != nil {
				t.Fatal(err)
			}
			view := fixture.completion(t)
			if err := run.trackBackgroundExecution(runningExecutionResult(t, view)); err != nil {
				t.Fatal(err)
			}
			installNotificationFailure(t, fixture, false)
			fixture.service.executionCompleted(fixture.actor, fixture.token, fixture.conversation, view)
			switch action {
			case "stop":
				if err := fixture.service.Stop(context.Background(), fixture.actor, fixture.conversation, fixture.token); err != nil {
					t.Fatal(err)
				}
				_ = run.Execute(func(Event) error { return nil })
				fixture.waitIdle(t)
				assertBackgroundNotification(t, fixture, view.ExecutionID, "cancelled")
			case "close":
				closed := make(chan struct{})
				go func() { fixture.service.Close(); close(closed) }()
				select {
				case <-closed:
				case <-time.After(time.Second):
					t.Fatal("Close waited for notification retry backoff")
				}
			case "revoke":
				if err := fixture.audit.RevokeSession(context.Background(), fixture.token); err != nil {
					t.Fatal(err)
				}
				_ = run.Execute(func(Event) error { return nil })
				fixture.waitIdle(t)
				assertBackgroundNotification(t, fixture, view.ExecutionID, "cancelled")
			}
			if fixture.calls.Load() != 0 {
				t.Fatal("stopped notification retry reached the provider")
			}
		})
	}
}

func TestUserShellStopWaitsForNormalProviderRequest(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	stopped, natural, model := f.completion(t), f.completion(t), f.completion(t)
	if _, err := f.db.Exec("UPDATE execution_operations SET stop_requested_by='user',status='cancelled' WHERE id=$1", stopped.ExecutionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE execution_operations SET stop_requested_by='model',status='cancelled' WHERE id=$1", model.ExecutionID); err != nil {
		t.Fatal(err)
	}
	stopped.Status = "cancelled"
	f.service.executionCompleted(f.actor, f.token, f.conversation, stopped)
	f.waitIdle(t)
	if f.calls.Load() != 0 {
		t.Fatal("a user stop started a separate provider request")
	}

	send := func(conversation idgen.ID, expected bool) {
		t.Helper()
		run, err := f.service.Start(ctx, f.actor, f.token, conversation, "Continue the test normally")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan Turn, 1)
		go func() { done <- run.Execute(func(Event) error { return nil }) }()
		got := f.next(t)
		close(got.release)
		const prefix = "the user requested stop from the interface"
		body := string(got.body)
		count := strings.Count(body, prefix)
		if expected {
			if count != 1 || !strings.Contains(body, fmt.Sprint(stopped.ExecutionID)) || !strings.Contains(body, "Do not rerun") ||
				!strings.Contains(body, "cancelled") || !strings.Contains(body, "stop_requested_by") {
				t.Fatalf("normal provider request missed the unique stop fact: %s", body)
			}
			if strings.Contains(body, fmt.Sprint(natural.ExecutionID)) || strings.Contains(body, fmt.Sprint(model.ExecutionID)) {
				t.Fatal("unrelated execution was attributed to the interface")
			}
		} else if count != 0 {
			t.Fatalf("duplicate or cross-conversation stop fact: %s", body)
		}
		select {
		case finished := <-done:
			if finished.Status != "completed" {
				t.Fatalf("normal model turn failed: %+v", finished)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("normal turn did not finish")
		}
	}
	var modelID idgen.ID
	if err := f.db.QueryRow("SELECT model_id FROM ai_conversations WHERE id=$1", f.conversation).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	other, err := f.service.Create(ctx, f.actor, modelID)
	if err != nil {
		t.Fatal(err)
	}
	send(other.ID, false)
	send(f.conversation, true)
	send(f.conversation, true) // Same historical observation, never a second injection.
}
