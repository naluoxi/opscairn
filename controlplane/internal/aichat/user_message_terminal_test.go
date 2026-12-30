package aichat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestTerminalAdmissionEitherAdoptsAcceptedSteeringOrRejectsStale(t *testing.T) {
	f := newBackgroundFixture(t)
	run, done, first := startMessageRun(t, f)
	var acceptedMu sync.Mutex
	accepted := map[idgen.ID]string{}
	var submissions sync.WaitGroup
	start := make(chan struct{})
	for ordinal := 0; ordinal < 12; ordinal++ {
		requestID := fmt.Sprint(f.service.ids.NewID())
		submissions.Add(1)
		go func() {
			defer submissions.Done()
			<-start
			content := "terminal-admission-" + requestID
			message, err := f.service.SubmitMessage(context.Background(), f.actor, f.token, f.conversation,
				MessageInput{RequestID: requestID, TargetTurnID: run.turn.ID, Mode: "steer", Content: content})
			if errors.Is(err, ErrMessageStale) {
				return
			}
			if err != nil {
				t.Error("terminal admission failed unexpectedly", err)
				return
			}
			acceptedMu.Lock()
			accepted[message.ID] = content
			acceptedMu.Unlock()
		}()
	}
	var bodies strings.Builder
	collectorDone := make(chan struct{})
	stopCollector := make(chan struct{})
	go func() {
		defer close(collectorDone)
		for {
			select {
			case request := <-f.requests:
				bodies.Write(request.body)
				close(request.release)
			case <-stopCollector:
				return
			}
		}
	}()
	close(start)
	close(first.release)
	turn := messageTurn(t, done)
	submissions.Wait()
	close(stopCollector)
	<-collectorDone
	if turn.Status != "completed" {
		t.Fatal("terminal continuation failed", turn.Error)
	}
	messages, err := f.service.Messages(context.Background(), f.actor, f.conversation)
	if err != nil || len(messages) != len(accepted) {
		t.Fatal("accepted receipts were lost", err)
	}
	for _, message := range messages {
		if message.Status != "included" || message.AppliedTurnID != run.turn.ID || !strings.Contains(bodies.String(), accepted[message.ID]) {
			t.Fatal("accepted steering was neither included nor explicitly rejected", message.ID, message.Status)
		}
	}
}

func TestCompactionRetainsAdoptedSteeringFromIncompleteHistory(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0, reasoning='medium'; UPDATE ai_models SET max_context_tokens=4000,max_output_tokens=400"); err != nil {
		t.Fatal(err)
	}
	previous, message := f.service.ids.NewID(), f.service.ids.NewID()
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status,output,error)
VALUES($1,$2,$3,$4,'failed','recorded incomplete facts','interrupted')`, previous, f.conversation, f.actor.ID, strings.Repeat("Previously observed operational fact. ", 400)); err != nil {
		t.Fatal(err)
	}
	const content = "adopted-user-goal-for-compaction"
	if _, err := f.db.Exec(`INSERT INTO ai_user_messages(id,conversation_id,user_id,session_hash,request_id,request_hash,target_turn_id,applied_turn_id,mode,content,status,included_at)
VALUES($1,$2,$3,'fixture-session',$4,$5,$6,$6,'steer',$7,'included',clock_timestamp())`, message, f.conversation, f.actor.ID, fmt.Sprint(message), strings.Repeat("0", 64), previous, content); err != nil {
		t.Fatal(err)
	}
	_, done, summaryRequest := startMessageRun(t, f)
	if !strings.Contains(string(summaryRequest.body), content) || !strings.Contains(string(summaryRequest.body), "incomplete") || !strings.Contains(string(summaryRequest.body), contextCompactionPrompt) {
		t.Fatal("compaction omitted genuine adopted input or incomplete outcome")
	}
	if !strings.Contains(string(summaryRequest.body), `"effort":"medium"`) {
		t.Fatal("Responses compaction dropped the selected medium effort")
	}
	turns, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(turns) != 2 || !turns[1].Compacting || len(turns[1].Segments) != 0 {
		t.Fatal("reconnect lost the active compaction", err)
	}
	close(summaryRequest.release)
	continued := f.next(t)
	if !strings.Contains(string(continued.body), contextSummaryNotice) || strings.Contains(string(continued.body), "Previously observed operational fact.") {
		t.Fatal("compaction did not replace covered history with its checkpoint")
	}
	turns, err = f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(turns) != 2 || turns[1].Compacting || turns[1].Phase != "waiting" ||
		len(turns[1].Segments) != 1 || turns[1].Segments[0].Type != "compacted" {
		t.Fatal("reconnect lost the completed compaction before the next response", err)
	}
	close(continued.release)
	if turn := messageTurn(t, done); turn.Status != "completed" {
		t.Fatal("compacted continuation failed", turn.Error)
	}
	var count int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1 AND through_turn_id=$2", f.conversation, previous).Scan(&count); err != nil || count != 1 {
		t.Fatal("compaction did not persist the incomplete-history checkpoint", count, err)
	}
}

func TestCompactionRetainsOwnerHistoryAfterResourceRevocation(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0; UPDATE ai_models SET max_context_tokens=4001"); err != nil {
		t.Fatal(err)
	}
	start := func() (<-chan Turn, backgroundRequest) {
		t.Helper()
		run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "X")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan Turn, 1)
		go func() { done <- run.Execute(func(Event) error { return nil }) }()
		return done, f.next(t)
	}
	// At capacity 4001, 3600 is below 90% and 3601 is just over it. The
	// new one-character input contributes one estimated token to prior usage.
	for _, usage := range []int{3599, 3600} {
		done, request := start()
		if strings.Contains(string(request.body), contextCompactionPrompt) {
			t.Fatal("summary dispatched before reaching 90%")
		}
		close(request.release)
		turn := messageTurn(t, done)
		if turn.Status != "completed" {
			t.Fatal(turn.Error)
		}
		if _, err := f.db.Exec("UPDATE ai_turns SET usage=jsonb_build_object('context_tokens',$2::int) WHERE id=$1", turn.ID, usage); err != nil {
			t.Fatal(err)
		}
	}
	tool := f.service.ids.NewID()
	args := f.service.vault.Seal(fmt.Sprintf("ai-tool-args:%d", tool), []byte(`{}`))
	refs := fmt.Sprintf(`[{"kind":"host","id":"%d"}]`, f.host)
	if _, err := f.db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,resource_refs)
SELECT $1,id,'reference','asset_get_metrics','completed',$2,$3 FROM ai_turns WHERE conversation_id=$4 ORDER BY id DESC LIMIT 1`, tool, args, refs, f.conversation); err != nil {
		t.Fatal(err)
	}
	done, request := start()
	if !strings.Contains(string(request.body), contextCompactionPrompt) {
		t.Fatal("expected compaction at threshold")
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", f.actor.ID, f.host); err != nil {
		t.Fatal(err)
	}
	close(request.release)
	next := f.next(t)
	close(next.release)
	turn := messageTurn(t, done)
	if turn.Status != "completed" || !turn.Usage.Compacted || f.calls.Load() != 4 {
		t.Fatal("resource revocation interrupted owner history compaction", turn.Status, turn.Error)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1", f.conversation).Scan(&count); err != nil || count != 1 {
		t.Fatal("owner history checkpoint missing", count, err)
	}
}

func TestCancelSelectedQueueDoesNotInterruptFollowingMessages(t *testing.T) {
	f := newBackgroundFixture(t)
	run, done, first := startMessageRun(t, f)
	cancelled := submitMessage(t, f, run.turn.ID, "queue", "cancel-selected-queue-marker")
	following := submitMessage(t, f, run.turn.ID, "queue", "preserve-following-queue-marker")
	// Hold worker admission until the original turn's durable finish releases
	// its foreign-key locks; then pause exactly the selected queue's Start.
	f.service.mu.Lock()
	f.service.messageWorkers[f.conversation] = true
	f.service.mu.Unlock()
	close(first.release)
	if turn := messageTurn(t, done); turn.Status != "completed" {
		t.Fatal("original turn failed", turn.Error)
	}
	blocker, err := f.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var pid int
	if err := blocker.QueryRow("SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.Exec("SELECT id FROM users WHERE id=$1 FOR UPDATE", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	f.service.mu.Lock()
	delete(f.service.messageWorkers, f.conversation)
	f.service.mu.Unlock()
	f.service.startMessageContinuation(f.conversation)
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err := f.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)) AND query='SELECT enabled FROM users WHERE id=$1 FOR SHARE')", pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queue worker did not reach the admission boundary")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := f.service.CancelMessage(context.Background(), f.actor, f.token, f.conversation, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	request := f.next(t)
	if !strings.Contains(string(request.body), following.Content) || strings.Contains(string(request.body), cancelled.Content) {
		t.Fatal("cancel selected queue changed the following input")
	}
	close(request.release)
	waitMessages(t, f, 2)
	messages, err := f.service.Messages(context.Background(), f.actor, f.conversation)
	if err != nil || len(messages) != 2 || messages[0].Status != "cancelled" || messages[1].Status != "included" {
		t.Fatal("single cancellation interrupted unrelated queued input", messages, err)
	}
}

func TestRetainedImageFallsBackToLibraryAfterReopen(t *testing.T) {
	f := newBackgroundFixture(t)
	f.service.WithLibrary(ailibrary.New(f.db, f.service.ids, f.service.vault, t.TempDir()))
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0; UPDATE ai_models SET supports_images=true, max_context_tokens=160000"); err != nil {
		t.Fatal(err)
	}
	// Put the image in the recent suffix, with a separate older turn that can be compressed.
	_, first, reply := startMessageRun(t, f)
	close(reply.release)
	if turn := messageTurn(t, first); turn.Status != "completed" {
		t.Fatal(turn.Error)
	}
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aIxcAAAAASUVORK5CYII="
	imageRun, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Recent photo", SendOptions{Images: []Image{{MediaType: "image/png", Data: png}}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() { done <- imageRun.Execute(func(Event) error { return nil }) }()
	close(f.next(t).release)
	imageTurn := messageTurn(t, done)
	if imageTurn.Status != "completed" {
		t.Fatal(imageTurn.Error)
	}
	if _, err := f.db.Exec("UPDATE ai_turns SET usage=jsonb_build_object('context_tokens',150000) WHERE id=$1", imageTurn.ID); err != nil {
		t.Fatal(err)
	}
	_, continued, summary := startMessageRun(t, f)
	if !strings.Contains(string(summary.body), contextCompactionPrompt) || strings.Contains(string(summary.body), png) {
		t.Fatal("expected a text-only summary request")
	}
	close(summary.release)
	next := f.next(t)
	if strings.Count(string(next.body), png) != 1 {
		t.Fatal("expected one original recent image in the continuation")
	}
	close(next.release)
	if turn := messageTurn(t, continued); turn.Status != "completed" {
		t.Fatal(turn.Error)
	}
	if _, err := f.db.Exec("UPDATE ai_models SET supports_images=false,version=version+1 WHERE id=$1", imageTurn.ModelID); err != nil {
		t.Fatal(err)
	}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Continue with text only", SendOptions{ModelID: imageTurn.ModelID})
	if err != nil {
		t.Fatal(err)
	}
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	textOnly := f.next(t)
	close(textOnly.release)
	if turn := messageTurn(t, done); turn.Status != "completed" {
		t.Fatal(turn.Error)
	}
	if strings.Contains(string(textOnly.body), png) || !strings.Contains(string(textOnly.body), fmt.Sprint(imageTurn.Images[0].ID)) {
		t.Fatal("expected only the library reference on non-vision replay")
	}
}
