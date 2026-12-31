package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
)

func executeMemoryCall(t *testing.T, run *Run, id, name string, arguments any) memory.Mutation {
	t.Helper()
	raw, err := json.Marshal(arguments)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := run.executeTool(aitools.Call{ID: id, Name: name, Arguments: raw}, func(Event) error { return nil })
	if err != nil || outcome.Failed {
		t.Fatalf("%s failed: %v %s", name, err, outcome.Data)
	}
	var result memory.Mutation
	if err := json.Unmarshal(outcome.Data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func finishMemoryRun(t *testing.T, f *backgroundFixture, run *Run) (Turn, Turn) {
	t.Helper()
	completed := make(chan Turn, 1)
	emitted := make(chan Turn, 1)
	go func() {
		completed <- run.Execute(func(event Event) error {
			if event.Type == "done" && event.Turn != nil {
				emitted <- *event.Turn
			}
			return nil
		})
	}()
	request := f.next(t)
	if !strings.Contains(string(request.body), `"memory_save"`) {
		t.Fatal("V8 memory tools were not declared to the provider")
	}
	close(request.release)
	select {
	case turn := <-completed:
		return turn, <-emitted
	case <-time.After(10 * time.Second):
		t.Fatal("memory turn did not finish")
		return Turn{}, Turn{}
	}
}

func TestMemoryToolsPersistSourcesAndNetChangesWithoutApproval(t *testing.T) {
	f := newBackgroundFixture(t)
	f.service.WithMemory(memory.New(f.db, f.service.ids, f.audit))
	run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Remember this preference")
	if err != nil {
		t.Fatal(err)
	}
	created := executeMemoryCall(t, run, "remember", "memory_save", map[string]any{"kind": "personal", "content": "Use concise progress reports. Keep evidence and remaining work.", "fact_type": "fact"})
	updated := executeMemoryCall(t, run, "correct", "memory_save", map[string]any{"memory_id": fmt.Sprint(created.Entry.ID), "expected_version": fmt.Sprint(created.Entry.Version), "content": "Report outcomes and remaining work first"})
	unchanged := executeMemoryCall(t, run, "already-current", "memory_save", map[string]any{"memory_id": fmt.Sprint(updated.Entry.ID), "expected_version": fmt.Sprint(updated.Entry.Version), "content": updated.Entry.Content})
	if !created.Changed || !updated.Changed || unchanged.Changed || updated.Entry.Content != "Report outcomes and remaining work first" || updated.Entry.Version != created.Entry.Version+1 || unchanged.Entry.Version != updated.Entry.Version {
		t.Fatal("memory writes lost content, created a no-op version or failed to update")
	}
	var sourceCall string
	if err := f.db.QueryRow("SELECT id::text FROM ai_tool_calls WHERE turn_id=$1 AND call_id='correct'", run.turn.ID).Scan(&sourceCall); err != nil {
		t.Fatal(err)
	}
	if updated.Entry.Source.Kind != "ai" || updated.Entry.Source.ConversationID != f.conversation || updated.Entry.Source.TurnID != run.turn.ID || updated.Entry.Source.ToolCallID != sourceCall {
		t.Fatal("memory source was not bound to the real tool record")
	}
	var operations int
	if err := f.db.QueryRow("SELECT count(*) FROM execution_operations WHERE conversation_id=$1", f.conversation).Scan(&operations); err != nil || operations != 0 {
		t.Fatal("memory content maintenance entered remote operation approvals", err)
	}
	finished, emitted := finishMemoryRun(t, f, run)
	for _, turn := range []Turn{finished, emitted} {
		if turn.Status != "completed" || len(turn.MemoryChanges) != 1 || turn.MemoryChanges[0].Action != "created" || turn.MemoryChanges[0].Before != nil || turn.MemoryChanges[0].After.Summary != updated.Entry.Content || turn.MemoryChanges[0].After.Body != "" {
			t.Fatalf("END did not expose one confirmed net change: %#v", turn.MemoryChanges)
		}
	}
	history, err := f.service.Turns(context.Background(), f.actor, f.conversation)
	if err != nil || len(history) != 1 || len(history[0].MemoryChanges) != 1 || history[0].MemoryChanges[0].ID != created.Entry.ID {
		t.Fatal("memory changes did not survive a history reload", err)
	}
}

func TestMemoryDeleteKeepsOwnConversationReadableAndProjectsDeletion(t *testing.T) {
	f := newBackgroundFixture(t)
	memories := memory.New(f.db, f.service.ids, f.audit)
	f.service.WithMemory(memories)
	created, err := memories.Save(context.Background(), f.actor, memory.SaveInput{Kind: "personal", Content: "Obsolete preference\nOriginal detail"}, memory.Source{Kind: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Forget that preference")
	if err != nil {
		t.Fatal(err)
	}
	deleted := executeMemoryCall(t, run, "forget", "memory_delete", map[string]any{"memory_id": fmt.Sprint(created.Entry.ID), "expected_version": fmt.Sprint(created.Entry.Version)})
	if !deleted.Changed || deleted.Entry.DeletedAt == nil {
		t.Fatal("deletion did not commit")
	}
	if err := run.authorized(run.ctx); err != nil {
		t.Fatal("deleting an entry invalidated its owner's conversation", err)
	}
	finished, _ := finishMemoryRun(t, f, run)
	if len(finished.MemoryChanges) != 1 || finished.MemoryChanges[0].Action != "deleted" || finished.MemoryChanges[0].Before == nil || finished.MemoryChanges[0].Before.Summary != created.Entry.Summary || finished.MemoryChanges[0].After.DeletedAt == nil {
		t.Fatal("confirmed deletion did not appear in the final projection")
	}
	if _, err := f.service.Turns(context.Background(), f.actor, f.conversation); err != nil {
		t.Fatal("deleted memory blocked history reload", err)
	}
}

func TestMemoryGrantRevocationPreservesDeliveredHistoryAndDeniesNewRead(t *testing.T) {
	f := newBackgroundFixture(t)
	memories := memory.New(f.db, f.service.ids, f.audit)
	f.service.WithMemory(memories)
	var admin auth.User
	if err := f.db.QueryRow("SELECT id,username,role,enabled FROM users WHERE role='admin' LIMIT 1").Scan(&admin.ID, &admin.Username, &admin.Role, &admin.Enabled); err != nil {
		t.Fatal(err)
	}
	created, err := memories.Save(context.Background(), &admin, memory.SaveInput{Kind: "environment", Content: "Shared environment relationship. Authorized environment content", RelatedHostIDs: []idgen.ID{f.host}}, memory.Source{Kind: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	granted, err := memories.SetReaders(context.Background(), &admin, created.Entry.ID, created.Entry.Version, []idgen.ID{f.actor.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE host_id=$1 AND user_id=$2", f.host, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Recall the shared relationship")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"memory_id": fmt.Sprint(created.Entry.ID)})
	outcome, err := run.executeTool(aitools.Call{ID: "recall", Name: "memory_read", Arguments: raw}, func(Event) error { return nil })
	if err != nil || outcome.Failed || !strings.Contains(string(outcome.Data), created.Entry.Summary) {
		t.Fatal("explicit memory grant incorrectly required host access", err)
	}
	if _, err := memories.SetReaders(context.Background(), &admin, created.Entry.ID, granted.Version, nil); err != nil {
		t.Fatal(err)
	}
	fresh, err := run.executeTool(aitools.Call{ID: "read-again", Name: "memory_read", Arguments: raw}, func(Event) error { return nil })
	if err != nil || !fresh.Failed || !strings.Contains(string(fresh.Data), "access_denied") || strings.Contains(string(fresh.Data), created.Entry.Summary) {
		t.Fatal("revoked memory was readable through a new tool call", err, string(fresh.Data))
	}
	finished, _ := finishMemoryRun(t, f, run)
	if finished.Status != "completed" || len(finished.Tools) != 2 {
		t.Fatal("revoked memory blocked the owner's conversation", finished.Status)
	}
	history, err := f.service.Turns(context.Background(), f.actor, f.conversation)
	if err != nil || len(history) != 1 || !strings.Contains(string(history[0].Tools[0].Result), created.Entry.Summary) {
		t.Fatal("previously delivered memory disappeared from conversation history", err)
	}
}

func TestUnknownMemoryWriteStopsOtherWritesAndDisablesFurtherTools(t *testing.T) {
	f := newBackgroundFixture(t)
	backend := &memoryToolBackend{saveError: memory.ErrOutcomeUnknown}
	f.service.memory = backend
	requests := make(chan map[string]json.RawMessage, 2)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		requests <- body
		w.Header().Set("Content-Type", "text/event-stream")
		if len(requests) == 1 {
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"function_call\",\"call_id\":\"first\",\"name\":\"memory_save\",\"arguments\":\"{\\\"kind\\\":\\\"personal\\\",\\\"content\\\":\\\"First\\\"}\",\"status\":\"completed\"},{\"type\":\"function_call\",\"call_id\":\"second\",\"name\":\"memory_save\",\"arguments\":\"{\\\"kind\\\":\\\"personal\\\",\\\"content\\\":\\\"Second\\\"}\",\"status\":\"completed\"}]}}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"The memory write is unconfirmed; do not retry.\"}]}]}}\n\n")
		}
	}))
	defer provider.Close()
	if _, err := f.db.Exec("UPDATE ai_models SET base_url=$1 WHERE id=(SELECT model_id FROM ai_conversations WHERE id=$2)", provider.URL, f.conversation); err != nil {
		t.Fatal(err)
	}
	run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Remember two preferences")
	if err != nil {
		t.Fatal(err)
	}
	finished := run.Execute(func(Event) error { return nil })
	first, second := <-requests, <-requests
	if first["tools"] == nil || string(first["tools"]) != string(second["tools"]) || !strings.Contains(string(second["input"]), "finish with a text answer") || backend.saveCalls != 1 || finished.Status != "completed" || len(finished.MemoryChanges) != 0 || !strings.Contains(finished.Output, "unconfirmed") {
		t.Fatal("an unknown memory write allowed another write or a false success")
	}
	var calls int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_tool_calls WHERE turn_id=$1", run.turn.ID).Scan(&calls); err != nil || calls != 1 {
		t.Fatal("a second memory mutation was started after an unknown result", err)
	}
	var outcome, auditContext string
	if err := f.db.QueryRow(`SELECT detail->>'outcome', detail->>'context' FROM audit_logs
WHERE action='ai.tool.finish' AND target=$1`, fmt.Sprint(run.turn.ID)).Scan(&outcome, &auditContext); err != nil {
		t.Fatal(err)
	}
	if outcome != "unknown" || !strings.HasSuffix(auditContext, " status=unknown") {
		t.Fatalf("unknown memory write was audited as %q (%s)", outcome, auditContext)
	}
}

func TestRepeatedInTurnCompactionRetainsReadProgress(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	memories := memory.New(f.db, f.service.ids, f.audit)
	f.service.WithMemory(memories)
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=90000"); err != nil {
		t.Fatal(err)
	}
	var targets []idgen.ID
	codes := []string{"A-389", "B-147"}
	const detail = "Synthetic detail excluded from the compacted request."
	for _, code := range codes {
		entry, err := memories.Save(ctx, f.actor, memory.SaveInput{Kind: "personal", Content: "Inspection batch"}, memory.Source{Kind: "manual"})
		if err != nil {
			t.Fatal(err)
		}
		// Simulate a pre-migration entry whose detail is omitted from the compact snapshot.
		if _, err := f.db.Exec("UPDATE memory_entries SET body=$1 WHERE id=$2", code+" "+strings.Repeat(detail, 35), entry.Entry.ID); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, entry.Entry.ID)
	}
	task := fmt.Sprintf("Read inspection entries %d then %d once each and report their codes.", targets[0], targets[1])
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, task)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	request := f.next(t)
	var initial struct{ Input []json.RawMessage }
	if err := json.Unmarshal(request.body, &initial); err != nil || len(initial.Input) < 2 ||
		!strings.Contains(string(initial.Input[1]), personalMemoryNotice) {
		t.Fatal("initial request did not include the private snapshot", err)
	}
	for i, target := range targets {
		// Provider-reported usage crosses the threshold after each successful read.
		arguments := fmt.Sprintf(`{"memory_id":"%d"}`, target)
		callID := fmt.Sprintf("read-%d", i)
		request.reply <- fmt.Sprintf("data: "+`{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"rs-%d","encrypted_content":"opaque-provider-state"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I will read the next batch."}]},{"type":"function_call","name":"memory_read","call_id":%q,"arguments":%q}],"usage":{"input_tokens":86000,"output_tokens":20}}}`+"\n\n", i, callID, arguments)
		summaryRequest := f.next(t)
		var summaryInput struct{ Input []json.RawMessage }
		if err := json.Unmarshal(summaryRequest.body, &summaryInput); err != nil || len(summaryInput.Input) < 2 ||
			string(summaryInput.Input[1]) != string(initial.Input[1]) {
			t.Fatal("in-turn summary changed the memory snapshot", err)
		}
		if !strings.Contains(string(summaryRequest.body), contextCompactionPrompt) || !strings.Contains(string(summaryRequest.body), task) || !strings.Contains(string(summaryRequest.body), codes[i]) ||
			!strings.Contains(string(summaryRequest.body), detail) || strings.Contains(string(summaryRequest.body), "opaque-provider-state") {
			t.Fatal("summarizer did not receive the returned tool result")
		}
		// The model-generated handoff deliberately omits tool names and target
		// IDs. The platform must still preserve which reads have already returned.
		handoff := strings.Join(codes[:i+1], ", ")
		summaryRequest.reply <- fixtureCompletedResponse(fixtureHandoff(handoff))
		request = f.next(t)
		var body struct {
			Input []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
				Type    string          `json:"type"`
				CallID  string          `json:"call_id"`
				Output  string          `json:"output"`
			} `json:"input"`
		}
		if err := json.Unmarshal(request.body, &body); err != nil || len(body.Input) < 5 {
			t.Fatal("invalid compressed continuation", err)
		}
		items := body.Input[len(body.Input)-5:]
		if items[1].Type != "reasoning" || items[2].Role != "assistant" || items[3].Type != "function_call" || items[3].CallID != callID ||
			items[4].Type != "function_call_output" || items[4].CallID != callID || !strings.Contains(items[4].Output, `"context_compacted":true`) {
			t.Fatal("resume did not preserve the real assistant turn and paired compacted tool result")
		}
		var content string
		if err := json.Unmarshal(items[0].Content, &content); err != nil {
			t.Fatal(err)
		}
		notice, data, ok := strings.Cut(content, "\n")
		var resumed struct{ Input []json.RawMessage }
		if err := json.Unmarshal(request.body, &resumed); err != nil || len(resumed.Input) < 3 ||
			string(resumed.Input[1]) != string(initial.Input[1]) {
			t.Fatal("resumed request changed the memory snapshot", err)
		}
		replayed, _ := json.Marshal(resumed.Input[2:])
		if !ok || items[0].Role != "user" || notice != inTurnCompactionNotice || strings.Contains(string(replayed), detail) ||
			!strings.Contains(string(body.Input[0].Content), compactionResumePrompt) {
			t.Fatal("lost in-turn handoff boundary or re-sent original tool output")
		}
		var state struct {
			Handoff string              `json:"handoff"`
			Tools   []compactToolRecord `json:"recent_tool_records"`
		}
		if err := json.Unmarshal([]byte(data), &state); err != nil || state.Handoff != "Progress\n- "+handoff || len(state.Tools) != i+1 {
			t.Fatal("lost findings or receipts across successive compactions", err)
		}
		for j, record := range state.Tools {
			if record.Name != "memory_read" || record.Status != "completed" || record.Target["memory_id"] != targets[j] {
				t.Fatal("handoff changed the tool identity, target, or status", record)
			}
		}
	}
	close(request.release)
	turn := messageTurn(t, done)
	if turn.Status != "completed" || !turn.Usage.Compacted || len(turn.Tools) != 2 || f.calls.Load() != 5 {
		t.Fatal("unexpected retries or incomplete compaction", turn.Error, len(turn.Tools), f.calls.Load())
	}
	_, nextDone, fresh := startMessageRun(t, f)
	if strings.Contains(string(fresh.body), compactionResumePrompt) {
		t.Fatal("new user turn inherited the previous turn's resume instruction")
	}
	close(fresh.release)
	if result := messageTurn(t, nextDone); result.Status != "completed" {
		t.Fatal(result.Error)
	}
}
