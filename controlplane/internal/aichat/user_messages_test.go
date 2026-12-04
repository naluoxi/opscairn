package aichat

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func startMessageRun(t *testing.T, f *backgroundFixture) (*Run, <-chan Turn, backgroundRequest) {
	t.Helper()
	run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "original authenticated request")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	return run, done, f.next(t)
}

func submitMessage(t *testing.T, f *backgroundFixture, turn idgen.ID, mode, text string) UserMessage {
	t.Helper()
	message, err := f.service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation,
		MessageInput{RequestID: fmt.Sprint(f.service.ids.NewID()), TargetTurnID: turn, Mode: mode, Content: text})
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func messageTurn(t *testing.T, done <-chan Turn) Turn {
	t.Helper()
	select {
	case turn := <-done:
		return turn
	case <-time.After(10 * time.Second):
		t.Fatal("message run did not finish")
		return Turn{}
	}
}

func waitMessages(t *testing.T, f *backgroundFixture, count int) []Turn {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		turns, err := f.service.Turns(context.Background(), f.actor, f.conversation)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) == count && turns[len(turns)-1].Status != "running" {
			return turns
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("queued turns did not finish")
		}
	}
}

func TestRunningSteeringContinuesFinalResponseAndSurvivesHistory(t *testing.T) {
	f := newBackgroundFixture(t)
	run, done, first := startMessageRun(t, f)
	message := submitMessage(t, f, run.turn.ID, "steer", "steering-marker: preserve the current target and explain the result")
	pending, err := f.service.Messages(context.Background(), f.actor, f.conversation)
	if err != nil || len(pending) != 1 || pending[0].Status != "pending" || strings.Contains(string(first.body), "steering-marker") {
		t.Fatal("steering changed an already dispatched request", err)
	}
	close(first.release)
	second := f.next(t)
	if !strings.Contains(string(second.body), "steering-marker") || !strings.Contains(string(second.body), "Recorded execution facts received.") {
		t.Fatal("terminal response did not continue with the real steering input")
	}
	close(second.release)
	finished := messageTurn(t, done)
	if finished.Status != "completed" || finished.ID != run.turn.ID || finished.Input != "original authenticated request" || len(finished.UserMessages) != 1 || finished.UserMessages[0].ID != message.ID || finished.UserMessages[0].Status != "included" {
		t.Fatalf("steering was lost or changed the original turn: %#v", finished)
	}
	turns := waitMessages(t, f, 1)
	if len(turns[0].UserMessages) != 1 || turns[0].UserMessages[0].AppliedTurnID != run.turn.ID {
		t.Fatal("adopted message did not survive history reload")
	}
	found := false
	for _, segment := range turns[0].Segments {
		found = found || segment.Type == "user_message" && segment.MessageID == message.ID
	}
	if !found {
		t.Fatal("adoption position was not persisted")
	}
	if _, err := f.service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation, MessageInput{RequestID: "late-new-key", TargetTurnID: run.turn.ID, Mode: "steer", Content: "late input"}); !errors.Is(err, ErrMessageStale) {
		t.Fatal("sealed terminal turn accepted a new steering message", err)
	}
}

func TestQueuedMessagesRunFIFOAndDoNotEnterCurrentRequest(t *testing.T) {
	f := newBackgroundFixture(t)
	run, done, first := startMessageRun(t, f)
	one := submitMessage(t, f, run.turn.ID, "queue", "first-queued-user-request")
	two := submitMessage(t, f, run.turn.ID, "queue", "second-queued-user-request")
	if strings.Contains(string(first.body), "queued-user-request") {
		t.Fatal("queued input was inserted into the original request")
	}
	close(first.release)
	if completed := messageTurn(t, done); completed.Status != "completed" {
		t.Fatal("original turn failed", completed.Error)
	}
	second := f.next(t)
	if !strings.Contains(string(second.body), "first-queued-user-request") || strings.Contains(string(second.body), "second-queued-user-request") {
		t.Fatal("queue order changed")
	}
	close(second.release)
	third := f.next(t)
	if !strings.Contains(string(third.body), "second-queued-user-request") {
		t.Fatal("second queued input did not start")
	}
	close(third.release)
	turns := waitMessages(t, f, 3)
	if turns[1].Input != one.Content || turns[2].Input != two.Content || turns[1].Source != "user" || turns[2].Source != "user" || turns[1].ID == turns[0].ID {
		t.Fatal("queued messages did not become distinct authenticated user turns")
	}
	messages, err := f.service.Messages(context.Background(), f.actor, f.conversation)
	if err != nil || len(messages) != 2 || messages[0].AppliedTurnID != turns[1].ID || messages[1].AppliedTurnID != turns[2].ID {
		t.Fatal("queue receipts did not link to their one actual turn", err)
	}
}

func TestStopCancelsPendingInputsAndExactReplayIsStable(t *testing.T) {
	f := newBackgroundFixture(t)
	run, done, _ := startMessageRun(t, f)
	input := MessageInput{RequestID: "stable-original-receipt", TargetTurnID: run.turn.ID, Mode: "queue", Content: "must-not-run-after-stop"}
	message, err := f.service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation, input)
	if err != nil {
		t.Fatal(err)
	}
	steer := submitMessage(t, f, run.turn.ID, "steer", "must-not-be-adopted")
	if err := f.service.CancelMessage(context.Background(), f.actor, f.token, f.conversation, steer.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Stop(context.Background(), f.actor, f.conversation, f.token); err != nil {
		t.Fatal(err)
	}
	if turn := messageTurn(t, done); turn.Status != "cancelled" {
		t.Fatal("Stop did not cancel the original run")
	}
	replayed, err := f.service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation, input)
	if err != nil || replayed.ID != message.ID || replayed.Status != "cancelled" {
		t.Fatal("exact replay after Stop manufactured another message", err)
	}
	input.Content += " changed"
	if _, err := f.service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation, input); !errors.Is(err, ErrMessageConflict) {
		t.Fatal("same idempotency key changed content", err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_user_messages WHERE status='pending'").Scan(&count); err != nil || count != 0 || f.calls.Load() != 1 {
		t.Fatal("Stop left dispatchable messages or started a queued request", err)
	}
}

func TestMessagesPauseOnSessionRevocationAndRecoverNeverReplays(t *testing.T) {
	f := newBackgroundFixture(t)
	run, done, first := startMessageRun(t, f)
	submitMessage(t, f, run.turn.ID, "queue", "must-not-run-with-revoked-session")
	if _, err := f.db.Exec("UPDATE sessions SET revoked_at=now() WHERE user_id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	close(first.release)
	if turn := messageTurn(t, done); turn.Status == "completed" {
		t.Fatal("revoked session kept advancing")
	}
	var status string
	if err := f.db.QueryRow("SELECT status FROM ai_user_messages").Scan(&status); err != nil || status != "interrupted" || f.calls.Load() != 1 {
		t.Fatal("revoked queue did not retain an interrupted receipt", err)
	}
	if _, err := f.db.Exec("UPDATE ai_user_messages SET status='pending',error='' "); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow("SELECT status FROM ai_user_messages").Scan(&status); err != nil || status != "interrupted" || f.calls.Load() != 1 {
		t.Fatal("startup recovery replayed pending user input", err)
	}
}

func TestPortableSteeringPreservesAuthenticatedInputBetweenFacts(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		turn := Turn{ID: 10, Input: "original", Output: "beforeafter", Status: "completed",
			UserMessages: []UserMessage{{ID: 20, AppliedTurnID: 10, Mode: "steer", Status: "included", Content: "actual-user-correction"}},
			Segments:     []Segment{{Type: "text", Text: "before"}, {Type: "user_message", MessageID: 20}, {Type: "text", Text: "after"}}}
		items, err := historyItems(protocol, portableHistory(protocol, turn))
		if err != nil || len(items) != 3 {
			t.Fatal("portable steering history lost its ordered input", protocol, err)
		}
		var input map[string]any
		if err := json.Unmarshal(items[1], &input); err != nil || input["role"] != "user" || input["content"] != "actual-user-correction" || !strings.Contains(string(items[0]), "before") || !strings.Contains(string(items[2]), "after") {
			t.Fatal("actual user input became an assistant or platform fact", protocol, err)
		}
	}
}

// This wrapper commits to the real temporary PostgreSQL database and only loses
// the successful COMMIT reply reported to the application.
type messageLostCommitConnector struct {
	driver.Connector
	lose *atomic.Bool
}

func (c messageLostCommitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return messageLostCommitConn{Conn: conn, lose: c.lose}, nil
}

type messageLostCommitConn struct {
	driver.Conn
	lose *atomic.Bool
}

func (c messageLostCommitConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return messageLostCommitTx{Tx: tx, lose: c.lose}, nil
}

type messageLostCommitTx struct {
	driver.Tx
	lose *atomic.Bool
}

func (t messageLostCommitTx) Commit() error {
	if err := t.Tx.Commit(); err != nil {
		return err
	}
	if t.lose.CompareAndSwap(true, false) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestMessageUnknownCommitKeepsOriginalReceiptWithoutDuplicateQueue(t *testing.T) {
	f := newBackgroundFixture(t)
	run, done, first := startMessageRun(t, f)
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil {
		t.Fatal("invalid isolated database configuration")
	}
	var schema string
	if err := f.db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = schema
	lose := &atomic.Bool{}
	lose.Store(true)
	db := sql.OpenDB(messageLostCommitConnector{Connector: stdlib.GetConnector(*cfg), lose: lose})
	t.Cleanup(func() { db.Close() })
	service := New(db, f.service.ids, f.service.vault, f.service.access, f.audit)
	t.Cleanup(service.Close)
	input := MessageInput{RequestID: "lost-message-commit-reply", TargetTurnID: run.turn.ID, Mode: "queue", Content: "one-authenticated-receipt"}
	if _, err := service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation, input); !errors.Is(err, ErrMessageOutcomeUnknown) {
		t.Fatal("lost COMMIT reply was not preserved", err)
	}
	replayed, err := f.service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation, input)
	if err != nil || replayed.Status != "pending" || replayed.Content != input.Content {
		t.Fatal("same key could not recover the committed receipt", err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_user_messages").Scan(&count); err != nil || count != 1 {
		t.Fatal("receipt recovery duplicated user input", err)
	}
	close(first.release)
	messageTurn(t, done)
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := f.db.QueryRow("SELECT status FROM ai_user_messages").Scan(&replayed.Status); err != nil {
			t.Fatal(err)
		}
		if replayed.Status == "interrupted" {
			break
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("unknown admission was not kept as an explicit interrupted input")
		}
	}
	if f.calls.Load() != 1 {
		t.Fatal("unknown admission dispatched another request")
	}
}
