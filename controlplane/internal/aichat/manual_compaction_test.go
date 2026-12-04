package aichat

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
)

// Freeze every column, including native history and the original turn's own usage.
func manualHistory(t *testing.T, f *backgroundFixture) string {
	t.Helper()
	var raw string
	if err := f.db.QueryRow("SELECT COALESCE(jsonb_agg(to_jsonb(t) ORDER BY t.id), '[]')::text FROM ai_turns t WHERE conversation_id=$1", f.conversation).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func storedCompactionUsage(t *testing.T, f *backgroundFixture) Usage {
	t.Helper()
	var raw []byte
	var usage Usage
	if err := f.db.QueryRow("SELECT compaction_usage FROM ai_conversations WHERE id=$1", f.conversation).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &usage); err != nil {
		t.Fatal(err)
	}
	return usage
}

type compactCall struct {
	result CompactResult
	err    error
}

func startManualCompact(t *testing.T, f *backgroundFixture) (<-chan compactCall, backgroundRequest) {
	t.Helper()
	done := make(chan compactCall, 1)
	ctx := t.Context()
	go func() {
		result, err := f.service.Compact(ctx, f.actor, f.token, f.conversation)
		done <- compactCall{result, err}
	}()
	select {
	case completed := <-done:
		t.Fatalf("compaction ended before requesting a summary: %+v", completed)
	case request := <-f.requests:
		return done, request
	case <-time.After(10 * time.Second):
		t.Fatal("manual compaction did not request its summary")
	}
	return nil, backgroundRequest{}
}

func finishManualCompact(t *testing.T, done <-chan compactCall) compactCall {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(10 * time.Second):
		t.Fatal("manual compaction did not finish after its provider replied")
		return compactCall{}
	}
}

func TestManualCompactionKeepsPrefixHistoryAndUsage(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	empty, err := f.service.Compact(ctx, f.actor, f.token, f.conversation)
	if err != nil || empty.Compacted || empty.Usage != nil || f.calls.Load() != 0 {
		t.Fatalf("empty conversation issued work: %+v, %v", empty, err)
	}
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=100000"); err != nil {
		t.Fatal(err)
	}
	memories := memory.New(f.db, f.service.ids, f.audit)
	f.service.WithMemory(memories)
	const privateNote = "synthetic-snapshot-only-7WQ"
	initialNote, err := memories.Save(ctx, f.actor, memory.SaveInput{Kind: memory.Personal, Summary: privateNote}, memory.Source{Kind: "manual"})
	if err != nil {
		t.Fatal(err)
	}

	_, finished, initial := startMessageRun(t, f)
	if _, err := f.service.Compact(ctx, f.actor, f.token, f.conversation); !errors.Is(err, ErrBusy) {
		t.Fatalf("compaction admitted during a normal turn: %v", err)
	}
	close(initial.release)
	first := messageTurn(t, finished)
	if first.Status != "completed" {
		t.Fatal(first.Error)
	}
	const revisedNote = "synthetic-snapshot-revised-3B"
	if _, err := memories.Save(ctx, f.actor, memory.SaveInput{
		ID: initialNote.Entry.ID, Version: initialNote.Entry.Version, Kind: memory.Personal, Summary: revisedNote,
	}, memory.Source{Kind: "manual"}); err != nil {
		t.Fatal(err)
	}
	before := manualHistory(t, f)
	done, summary := startManualCompact(t, f)
	if _, err := f.service.Compact(ctx, f.actor, f.token, f.conversation); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent compaction admitted: %v", err)
	}
	if _, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "concurrent ordinary turn"); !errors.Is(err, ErrBusy) {
		t.Fatalf("ordinary turn admitted during compaction: %v", err)
	}

	var normal, manual struct {
		Input []json.RawMessage
		Tools json.RawMessage
	}
	if err := json.Unmarshal(initial.body, &normal); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(summary.body, &manual); err != nil {
		t.Fatal(err)
	}
	if len(normal.Input) < 3 || len(manual.Input) <= len(normal.Input) ||
		!bytes.Equal(normal.Tools, manual.Tools) || len(normal.Tools) == 0 ||
		!bytes.Equal(normal.Input[0], manual.Input[0]) || !bytes.Equal(normal.Input[1], manual.Input[1]) ||
		!bytes.Contains(manual.Input[1], []byte(privateNote)) || bytes.Count(summary.body, []byte(privateNote)) != 1 ||
		bytes.Contains(summary.body, []byte(revisedNote)) {
		t.Fatal("summary lost the ordinary system, tools, or separate personal memory prefix")
	}
	task := string(manual.Input[len(manual.Input)-1])
	if !strings.Contains(task, contextCompactionTask) ||
		!strings.Contains(strings.ToLower(task), "never copy facts from the separate personal memory snapshot") {
		t.Fatal("summary request omitted its final handoff task or personal-memory boundary")
	}

	const fact = "recorded repair completed on host QA-17"
	reply := strings.Replace(fixtureCompletedResponse(fixtureHandoff(fact)), `"output":[`,
		`"usage":{"input_tokens":51,"output_tokens":7,"input_tokens_details":{"cached_tokens":13}},"output":[`, 1)
	summary.reply <- reply
	completed := finishManualCompact(t, done)
	if completed.err != nil || !completed.result.Compacted || completed.result.ThroughTurnID != first.ID ||
		completed.result.Usage == nil || !completed.result.Usage.Compacted || completed.result.Usage.ModelRequests != 1 ||
		!completed.result.Usage.ContextEstimated || completed.result.Usage.ContextTokens <= 0 {
		t.Fatalf("manual compaction did not cover the terminal turn: %+v", completed)
	}
	again, err := f.service.Compact(ctx, f.actor, f.token, f.conversation)
	if err != nil || again.Compacted || again.ThroughTurnID != first.ID || again.Usage != nil || f.calls.Load() != 2 || manualHistory(t, f) != before {
		t.Fatalf("duplicate compact changed history or called the model: %+v, %v", again, err)
	}
	usage := storedCompactionUsage(t, f)
	stats, err := f.service.conversationCache(ctx, f.conversation)
	if err != nil || usage.ModelRequests != 1 || usage.InputTokens != 51 || usage.OutputTokens != 7 ||
		usage.CacheReadTokens != 13 || stats.Requests != 2 || stats.InputTokens != 51 || stats.ReadTokens != 13 {
		t.Fatalf("manual provider charge was lost or duplicated: %+v %+v %v", usage, stats, err)
	}
	checkpoint, err := f.service.checkpoint(ctx, f.conversation)
	if err != nil || checkpoint.Through != first.ID || !strings.Contains(checkpoint.Summary, fact) ||
		strings.Contains(checkpoint.Summary, privateNote) {
		t.Fatalf("incorrect persisted checkpoint: %+v %v", checkpoint, err)
	}
	_, nextDone, next := startMessageRun(t, f)
	if !bytes.Contains(next.body, []byte(fact)) || bytes.Count(next.body, []byte(revisedNote)) != 1 || bytes.Contains(next.body, []byte(privateNote)) ||
		bytes.Contains(next.body, []byte(contextCompactionPrompt)) {
		t.Fatal("the next user request lost the saved checkpoint or duplicated private memory")
	}
	close(next.release)
	if nextTurn := messageTurn(t, nextDone); nextTurn.Status != "completed" {
		t.Fatal(nextTurn.Error)
	}
}

func TestManualCompactionWithoutAutomaticThresholdPreservesPriorCheckpointOnFailure(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=0"); err != nil {
		t.Fatal(err)
	}
	_, firstDone, first := startMessageRun(t, f)
	close(first.release)
	original := messageTurn(t, firstDone)
	done, summary := startManualCompact(t, f)
	close(summary.release)
	if completed := finishManualCompact(t, done); completed.err != nil || !completed.result.Compacted {
		t.Fatalf("manual compact required an automatic threshold: %+v", completed)
	}
	checkpoint, err := f.service.checkpoint(ctx, f.conversation)
	if err != nil || checkpoint.Through != original.ID || checkpoint.ManualEstimate == nil ||
		checkpoint.ManualEstimate.ContextTokens <= 0 {
		t.Fatal("first checkpoint or its occupancy estimate missing", err)
	}
	storedCheckpoint := func() (int64, []byte) {
		t.Helper()
		var id int64
		var sealed []byte
		var count int
		err := f.db.QueryRowContext(ctx, `SELECT id, encrypted_summary, count(*) OVER ()
FROM ai_context_checkpoints WHERE conversation_id=$1 ORDER BY id DESC LIMIT 1`, f.conversation).Scan(&id, &sealed, &count)
		if err != nil || count != 1 || len(sealed) == 0 {
			t.Fatal("expected one encrypted checkpoint", count, err)
		}
		return id, sealed
	}
	priorID, priorSealed := storedCheckpoint()
	_, secondDone, second := startMessageRun(t, f)
	close(second.release)
	messageTurn(t, secondDone)
	before := manualHistory(t, f)
	done, summary = startManualCompact(t, f)
	summary.reply <- fixtureCompletedResponse("malformed summary")
	repair := f.next(t)
	repair.reply <- fixtureCompletedResponse("still malformed")
	if result := finishManualCompact(t, done); !errors.Is(result.err, ErrIncomplete) || result.result.Compacted {
		t.Fatalf("failed summary incorrectly succeeded: %+v", result)
	}
	after, err := f.service.checkpoint(ctx, f.conversation)
	if err != nil || !reflect.DeepEqual(after, checkpoint) || manualHistory(t, f) != before {
		t.Fatal("failed summary changed history or decoded checkpoint values", err)
	}
	afterID, afterSealed := storedCheckpoint()
	if afterID != priorID || !bytes.Equal(afterSealed, priorSealed) {
		t.Fatal("failed summary replaced or rewrote the stored checkpoint")
	}
	if usage := storedCompactionUsage(t, f); usage.ModelRequests != 3 || f.calls.Load() != 5 {
		t.Fatalf("failed requests lost usage or triggered an unsolicited continuation: %+v, calls=%d", usage, f.calls.Load())
	}
}

func TestManualCompactionRequiresOwnedActiveConversation(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	_, done, request := startMessageRun(t, f)
	close(request.release)
	messageTurn(t, done)
	before := manualHistory(t, f)
	other, password, err := f.audit.CreateUser(ctx, "compact-other-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := f.audit.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Compact(ctx, other, token, f.conversation); !errors.Is(err, authz.ErrNotFound) {
		t.Fatalf("foreign conversation accepted: %v", err)
	}
	archived := true
	if err := f.service.UpdateConversation(ctx, f.actor, f.conversation, ConversationUpdate{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Compact(ctx, f.actor, f.token, f.conversation); !errors.Is(err, authz.ErrNotFound) {
		t.Fatalf("archived conversation accepted: %v", err)
	}
	if f.calls.Load() != 1 || manualHistory(t, f) != before || storedCompactionUsage(t, f).ModelRequests != 0 {
		t.Fatal("rejected compaction dispatched a provider request or changed history/usage")
	}
}

func TestAcceptedCompactionInterruptedOnServiceShutdown(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	_, done, first := startMessageRun(t, f)
	close(first.release)
	original := messageTurn(t, done)
	history := manualHistory(t, f)
	accepted, err := f.service.BeginCompact(ctx, f.actor, f.token, f.conversation)
	if err != nil || accepted.ThroughTurnID != original.ID || accepted.Status != "running" {
		t.Fatalf("summary was not accepted: %+v %v", accepted, err)
	}
	f.next(t) // The provider is blocked and will only finish if its request is cancelled.
	storedOperation := func() []byte {
		t.Helper()
		var raw []byte
		if err := f.db.QueryRow("SELECT compaction_usage->'operation' FROM ai_conversations WHERE id=$1", f.conversation).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	running := storedOperation()
	var active compactRecord
	if err := json.Unmarshal(running, &active); err != nil || active.Status != "running" || active.OperationID == 0 || active.ThroughTurnID != original.ID {
		t.Fatalf("accepted operation was not durable before shutdown: %+v %v", active, err)
	}
	stopped := make(chan struct{})
	go func() {
		f.service.Close()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Panel shutdown did not cancel and drain the accepted summary")
	}

	reopened := New(f.db, f.service.ids, f.service.vault, f.service.access, f.audit)
	t.Cleanup(reopened.Close)
	interrupted := func() {
		t.Helper()
		rows, err := reopened.Turns(ctx, f.actor, f.conversation)
		if err != nil || len(rows) != 1 || rows[0].ID != original.ID || rows[0].Status != "completed" {
			t.Fatal("a new service lost the real turn when loading its conversation", err)
		}
		state := rows[0].ManualCompactionStatus
		if state == nil || state.Status != "failed" || state.ErrorCode != "compaction_interrupted" || state.Compacted {
			t.Fatalf("conversation history did not project the interruption: %+v", state)
		}
	}
	persistedInterrupted := func() {
		t.Helper()
		var state compactRecord
		if err := json.Unmarshal(storedOperation(), &state); err != nil || state.OperationID != active.OperationID ||
			state.Status != "failed" || state.ErrorCode != "compaction_interrupted" {
			t.Fatalf("interruption did not reach storage: %+v %v", state, err)
		}
	}
	noWork := func() {
		t.Helper()
		checkpoint, err := reopened.checkpoint(ctx, f.conversation)
		if err != nil || checkpoint.Through != 0 || f.calls.Load() != 2 || manualHistory(t, f) != history {
			t.Fatal("operation was replayed, original turns changed, or a checkpoint was published", err)
		}
	}
	interrupted()
	persistedInterrupted()
	// A hard stop cannot run Close. Restore the actual previously durable
	// running operation to exercise that startup path with the same identity.
	if _, err := f.db.Exec("UPDATE ai_conversations SET compaction_usage=jsonb_set(compaction_usage,'{operation}',$2::jsonb) WHERE id=$1",
		f.conversation, string(running)); err != nil {
		t.Fatal(err)
	}
	interrupted() // GET projects an orphan as interrupted without changing its stored running record.
	if !bytes.Equal(storedOperation(), running) {
		t.Fatal("reading an orphaned operation changed its stored state")
	}
	noWork()
	if err := reopened.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	interrupted()
	persistedInterrupted()
	noWork()
}

func TestConcurrentCompactionRequestsJoinOneAcceptedOperation(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	_, done, first := startMessageRun(t, f)
	close(first.release)
	original := messageTurn(t, done)
	type admission struct {
		state CompactAdmission
		err   error
	}
	const browsers = 6
	start := make(chan struct{})
	results := make(chan admission, browsers)
	for range browsers {
		go func() {
			<-start
			state, err := f.service.BeginCompact(ctx, f.actor, f.token, f.conversation)
			results <- admission{state, err}
		}()
	}
	close(start)
	request := f.next(t)
	for range browsers {
		select {
		case result := <-results:
			if result.err != nil || result.state.Status != "running" || result.state.ThroughTurnID != original.ID {
				t.Fatalf("concurrent browser did not join compression of the same real turn: %+v %v", result.state, result.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("duplicate request waited for the provider to finish")
		}
	}
	close(request.release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, err := f.service.Turns(ctx, f.actor, f.conversation)
		if err != nil || len(rows) != 1 || rows[0].ID != original.ID || rows[0].ManualCompactionStatus == nil {
			t.Fatal("conversation history did not contain the original turn and its manual command state", err)
		}
		state := rows[0].ManualCompactionStatus
		if state.Status == "completed" {
			break
		}
		if state.Status != "running" || time.Now().After(deadline) {
			t.Fatalf("accepted operation did not finish: %+v", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if f.calls.Load() != 2 || storedCompactionUsage(t, f).ModelRequests != 1 {
		t.Fatal("concurrent compaction dispatched or charged multiple summaries")
	}
}

func TestConversationHistoryRetainsLegacyManualEstimateWithoutStatus(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	_, done, first := startMessageRun(t, f)
	close(first.release)
	original := messageTurn(t, done)
	pending, summary := startManualCompact(t, f)
	close(summary.release)
	completed := finishManualCompact(t, pending)
	if completed.err != nil || !completed.result.Compacted || completed.result.Usage == nil {
		t.Fatal("could not establish the checkpoint", completed.err)
	}
	// Older checkpoints carry their encrypted estimate and predate both the
	// explicit pointer and persistent command state in conversation usage.
	if _, err := f.db.Exec("UPDATE ai_conversations SET compaction_usage=compaction_usage-'operation'-'manual_checkpoint_id' WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE ai_context_checkpoints SET is_manual=NULL, manual_duration_ms=NULL WHERE conversation_id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	rows, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(rows) != 1 || rows[0].ID != original.ID || rows[0].ManualCompactionStatus != nil ||
		rows[0].ManualCompactionActivity == nil || rows[0].ManualCompactionActivity.DurationMS != 0 ||
		rows[0].ManualCompaction == nil || rows[0].ManualCompaction.ContextTokens != completed.result.Usage.ContextTokens ||
		f.calls.Load() != 2 {
		t.Fatal("reloading the legacy conversation lost its estimate or manufactured new work", err)
	}
	raw, err := json.Marshal(rows[0].ManualCompactionActivity)
	if err != nil || string(raw) != "{}" {
		t.Fatal("a legacy checkpoint exposed a fabricated duration", string(raw), err)
	}
}

func TestManualCompactionActivitiesStayOnTheirOriginalTurns(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	type timing struct {
		turn     idgen.ID
		duration int
	}
	var operations []timing
	var prefix, tools json.RawMessage
	for i, fact := range []string{"first saved finding", "second saved finding"} {
		run, finished, normal := startMessageRun(t, f)
		var wire struct {
			Input []json.RawMessage
			Tools json.RawMessage
		}
		if err := json.Unmarshal(normal.body, &wire); err != nil || len(wire.Input) < 2 {
			t.Fatal("ordinary model request missing its input prefix", err)
		}
		if i == 0 {
			prefix, tools = wire.Input[0], wire.Tools
		} else {
			if !bytes.Equal(prefix, wire.Input[0]) || !bytes.Equal(tools, wire.Tools) ||
				!bytes.Contains(normal.body, []byte("first saved finding")) || bytes.Contains(normal.body, []byte("manual_compaction_activity")) {
				t.Fatal("activity changed the model prefix or displaced the previous handoff")
			}
			for _, prior := range run.history {
				if prior.ManualCompactionActivity != nil {
					t.Fatal("display activity entered the model's turn history")
				}
			}
		}
		close(normal.release)
		turn := messageTurn(t, finished)
		if turn.Status != "completed" {
			t.Fatal(turn.Error)
		}
		originals := manualHistory(t, f)
		started := time.Now()
		pending, summary := startManualCompact(t, f)
		hold := 30 * time.Millisecond
		if i > 0 {
			// Give each command a distinguishable duration, even on a slow test host.
			hold += time.Duration(operations[i-1].duration) * time.Millisecond
		}
		time.Sleep(hold)
		summary.reply <- fixtureCompletedResponse(fixtureHandoff(fact))
		result := finishManualCompact(t, pending)
		elapsed := time.Since(started).Milliseconds()
		if result.err != nil || !result.result.Compacted || result.result.ThroughTurnID != turn.ID {
			t.Fatal("summary did not complete on the intended turn", result.err)
		}
		var duration int
		err := f.db.QueryRowContext(ctx, `SELECT manual_duration_ms FROM ai_context_checkpoints
			WHERE conversation_id=$1 AND through_turn_id=$2 AND is_manual`, f.conversation, turn.ID).Scan(&duration)
		if err != nil || int64(duration) < hold.Milliseconds() || int64(duration) > elapsed+1 {
			t.Fatalf("stored duration %d ms did not cover the provider wait within %d ms: %v", duration, elapsed, err)
		}
		operations = append(operations, timing{turn.ID, duration})
		noop, err := f.service.Compact(ctx, f.actor, f.token, f.conversation)
		if err != nil || noop.Compacted || manualHistory(t, f) != originals {
			t.Fatal("duplicate compaction created work or changed ordinary history", err)
		}
	}
	reopened := New(f.db, f.service.ids, f.service.vault, f.service.access, f.audit)
	t.Cleanup(reopened.Close)
	rows, err := reopened.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(rows) != len(operations) || f.calls.Load() != 4 {
		t.Fatal("reopened history did not retain two ordinary turns and exactly two summary calls", len(rows), f.calls.Load(), err)
	}
	for i, row := range rows {
		if row.ID != operations[i].turn || row.ManualCompactionActivity == nil || row.ManualCompactionActivity.DurationMS != operations[i].duration {
			t.Fatalf("turn %d lost its own recorded duration or ordering", i+1)
		}
	}
	if rows[0].ManualCompaction != nil || rows[1].ManualCompaction == nil {
		t.Fatal("historical activities displaced the latest context estimate")
	}
	var count int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1", f.conversation).Scan(&count); err != nil || count != 2 {
		t.Fatal("expected exactly one checkpoint per successful manual command", count, err)
	}
}
