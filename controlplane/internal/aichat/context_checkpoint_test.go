package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func legacyV2Checkpoint(summary string) []byte {
	raw, _ := json.Marshal(map[string]any{"version": 2, "summary": summary})
	return raw
}

func TestCheckpointSummaryCompatibility(t *testing.T) {
	const summary = "用户选了 1，MariaDB 安装结果未知；先核实原执行，不能重试。"
	for _, test := range []struct {
		name          string
		raw           []byte
		hasIncomplete bool
		usable        bool
	}{
		{"legacy completed history", []byte(summary), false, true},
		{"legacy omitted incomplete history", []byte(summary), true, false},
		{"v2 completed history", legacyV2Checkpoint(summary), false, true},
		{"v2 includes incomplete history", legacyV2Checkpoint(summary), true, true},
		{"legacy JSON text", []byte(`{"decision":"selected 1"}`), false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, usable, err := decodeCheckpointSummary(test.raw, 1, test.hasIncomplete)
			if err != nil || usable != test.usable {
				t.Fatalf("usable=%v error=%v", usable, err)
			}
			if !usable {
				if got.Summary != "" {
					t.Fatal("discarded legacy checkpoint still exposed summary")
				}
				return
			}
			want := summary
			if test.name == "legacy JSON text" {
				want = string(test.raw)
			}
			if got.Summary != want {
				t.Fatalf("summary changed: %q", got.Summary)
			}
		})
	}
}

func TestCheckpointSummaryVersionAndRepeatedLoad(t *testing.T) {
	const summary = "Selected 1; installation outcome unknown, verify the original execution."
	raw := legacyV2Checkpoint(summary)
	var envelope struct {
		Version int    `json:"version"`
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Version != 2 || envelope.Summary != summary {
		t.Fatalf("invalid persisted checkpoint envelope: %s (%v)", raw, err)
	}
	for load := 0; load < 3; load++ {
		got, usable, err := decodeCheckpointSummary(raw, 1, true)
		if err != nil || !usable || got.Summary != summary {
			t.Fatalf("v2 checkpoint discarded because covered history includes incomplete turns: load=%d usable=%v error=%v", load, usable, err)
		}
	}
}

func TestCheckpointSummaryRejectsMalformedEnvelopes(t *testing.T) {
	for _, raw := range []string{
		`{"version":2}`,
		`{"version":2,"summary":null}`,
		`{"version":2,"summary":3}`,
		`{"version":2,"summary":" "}`,
		`{"version":3,"summary":null}`,
		`{"version":3,"summary":"summary","recent_start_turn_id":"2"}`,
		`{"version":3,"summary":"summary","recent_start_turn_id":"-1"}`,
	} {
		for _, hasIncomplete := range []bool{false, true} {
			_, usable, err := decodeCheckpointSummary([]byte(raw), 1, hasIncomplete)
			if usable || !errors.Is(err, ErrIncomplete) {
				t.Fatalf("malformed checkpoint accepted: %s usable=%v error=%v", raw, usable, err)
			}
		}
	}
}

func TestCompactionRequestRetainsReasoning(t *testing.T) {
	for _, test := range []struct {
		protocol string
		effort   string
		budget   int
		want     string
	}{
		{"responses", "medium", 0, `"reasoning":{"effort":"medium"}`},
		{"chat-completions", "37", 0, `"reasoning_effort":37`},
		{"anthropic", "high", 0, `"output_config":{"effort":"high"}`},
		{"anthropic", "", 3072, `"thinking":{"budget_tokens":3072,"type":"enabled"}`},
	} {
		t.Run(test.protocol+test.effort, func(t *testing.T) {
			model := Model{
				Protocol: test.protocol, Reasoning: test.effort, EffortFormat: "numeric",
				MaxOutputTokens: 3400, MaxContextTokens: 5000, ThinkingBudget: test.budget,
			}
			summary := compactionModel(model)
			_, body, err := buildRequest(summary, nil, "earlier facts")
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(body)
			if !strings.Contains(string(raw), test.want) || body["tools"] != nil {
				t.Fatal("incorrect reasoning or tools in summary request", string(raw))
			}
			if want := min(model.MaxOutputTokens, test.budget+500); summary.MaxOutputTokens != want {
				t.Fatalf("summary output limit = %d, want %d", summary.MaxOutputTokens, want)
			}
		})
	}
}

func TestCompactedBatchKeepsProtocolPairsAndOriginalReasoning(t *testing.T) {
	calls := []aitools.Call{{ID: "read-1"}, {ID: "read-2"}}
	large := json.RawMessage(`{"detail":"` + strings.Repeat("marker", 350) + `"}`)
	outcomes := []aitools.Outcome{{Data: large, Failed: true}, {Data: json.RawMessage(`{"observed":42}`)}}
	for _, test := range []struct {
		protocol string
		native   string
	}{
		{"responses", `[{"type":"reasoning","encrypted_content":"provider-state"},{"type":"function_call","call_id":"read-1"},{"type":"function_call","call_id":"read-2"}]`},
		{"chat-completions", `{"role":"assistant","reasoning_content":"provider-state","tool_calls":[{"id":"read-1"},{"id":"read-2"}]}`},
		{"anthropic", `[{"type":"thinking","signature":"provider-state"},{"type":"tool_use","id":"read-1"},{"type":"tool_use","id":"read-2"}]`},
	} {
		t.Run(test.protocol, func(t *testing.T) {
			original, err := resultItems(test.protocol, providerResult{native: json.RawMessage(test.native)})
			if err != nil {
				t.Fatal(err)
			}
			batch := completedToolBatch{assistant: original, calls: calls, outcomes: outcomes}
			projected := batch.compactItems(test.protocol)
			for i, native := range original {
				if string(projected[i]) != string(native) {
					t.Fatal("native assistant item was rewritten")
				}
			}
			results, _ := json.Marshal(projected[len(original):])
			for _, evidence := range []string{"read-1", "read-2", "context_compacted", `tool_returned_error\":true`, `observed\":42`} {
				if !strings.Contains(string(results), evidence) {
					t.Fatal("paired results lost evidence", evidence, string(results))
				}
			}
			if strings.Contains(string(results), "marker") || string(outcomes[0].Data) != string(large) {
				t.Fatal("large output was retained or the original tool record was mutated")
			}
		})
	}
}

func TestCompactionDropsOversizedNativeBatchTogetherAndKeepsSteering(t *testing.T) {
	f := newBackgroundFixture(t)
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0; UPDATE ai_models SET max_context_tokens=4000"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Continue the inspection.")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = f.service.Stop(ctx, f.actor, f.conversation, f.token)
		run.Execute(func(Event) error { return nil })
	}()
	batch := completedToolBatch{
		assistant: []json.RawMessage{
			json.RawMessage(`{"type":"reasoning","encrypted_content":"` + strings.Repeat("opaque-state", 1000) + `"}`),
			json.RawMessage(`{"type":"function_call","name":"asset_get_metrics","call_id":"large-batch"}`),
		},
		calls:    []aitools.Call{{ID: "large-batch"}},
		outcomes: []aitools.Outcome{{Data: json.RawMessage(`{"observed":42}`)}},
	}
	items := append(batch.assistant, toolResultItems("responses", batch.calls, batch.outcomes)...)
	batch.end = len(items)
	steering := userMessageItem(UserMessage{Content: "Use the revised threshold."})
	options := requestOptions{items: append(items, steering), lastBatch: &batch}
	done := make(chan error, 1)
	go func() { done <- run.compact(&options, &providerResult{}, func(Event) error { return nil }) }()
	request := f.next(t)
	if strings.Contains(string(request.body), "opaque-state") || !strings.Contains(string(request.body), "Use the revised threshold.") {
		t.Fatal("summarizer received opaque state or lost the adopted steering")
	}
	close(request.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !options.resuming || options.lastBatch != nil || len(options.items) != 2 ||
		!strings.Contains(string(options.items[0]), inTurnCompactionNotice) || string(options.items[1]) != string(steering) {
		t.Fatal("oversized native batch split or lost the genuine later input")
	}
}

func TestCheckpointRollingSummaryAndRecentSuffix(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0; UPDATE ai_models SET max_context_tokens=4000"); err != nil {
		t.Fatal(err)
	}
	old, recent := f.service.ids.NewID(), f.service.ids.NewID()
	const recentInput = "specific recent correction"
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES
($1,$3,$4,$5,'interrupted'),($2,$3,$4,$6,'failed')`, old, recent, f.conversation, f.actor.ID, strings.Repeat("old archive evidence ", 512), recentInput); err != nil {
		t.Fatal(err)
	}
	_, done, summary := startMessageRun(t, f)
	if body := string(summary.body); !strings.Contains(body, "old archive evidence") || strings.Count(body, recentInput) != 1 {
		t.Fatal("first summary did not read both parts of its coverage")
	}
	const handoff = "old findings captured in first checkpoint"
	summary.reply <- fixtureCompletedResponse(fixtureHandoff(handoff))
	continued := f.next(t)
	if body := string(continued.body); !strings.Contains(body, handoff) || strings.Count(body, recentInput) != 1 || strings.Contains(body, "old archive evidence") {
		t.Fatal("the continuation did not use summary plus recent suffix")
	}
	close(continued.release)
	finished := messageTurn(t, done)
	if finished.Status != "completed" {
		t.Fatal(finished.Error)
	}
	checkpoint, err := f.service.checkpoint(ctx, f.conversation)
	if err != nil || checkpoint.Version != 3 || checkpoint.Through != recent || checkpoint.RecentStart != recent {
		t.Fatalf("incorrect checkpoint boundaries: %+v %v", checkpoint, err)
	}
	reopened, done, next := startMessageRun(t, f)
	if len(reopened.history) != 3 || reopened.history[1].ID != recent || !strings.Contains(string(next.body), handoff) ||
		strings.Count(string(next.body), recentInput) != 1 || strings.Contains(string(next.body), contextCompactionPrompt) {
		t.Fatal("reopen did not restore the same recent history")
	}
	close(next.release)
	newest := messageTurn(t, done)
	if newest.Status != "completed" {
		t.Fatal(newest.Error)
	}
	if _, err := f.db.Exec("UPDATE ai_turns SET usage=jsonb_build_object('context_tokens',3800) WHERE id=$1", newest.ID); err != nil {
		t.Fatal(err)
	}
	_, done, summary = startMessageRun(t, f)
	if body := string(summary.body); !strings.Contains(body, contextCompactionPrompt) || !strings.Contains(body, handoff) ||
		strings.Count(body, "original authenticated request") != 2 || strings.Contains(body, recentInput) || strings.Contains(body, "old archive evidence") {
		t.Fatal("rolling summary did not use the prior summary and only newly covered turns")
	}
	close(summary.release)
	continued = f.next(t)
	if strings.Count(string(continued.body), recentInput) != 1 {
		t.Fatal("rolling continuation lost or duplicated the retained original")
	}
	close(continued.release)
	turn := messageTurn(t, done)
	if turn.Status != "completed" {
		t.Fatal(turn.Error)
	}
	duringAuto, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(duringAuto) != 5 {
		t.Fatal("reloading automatic compaction history", len(duringAuto), err)
	}
	for _, row := range duringAuto {
		if row.ManualCompactionActivity != nil {
			t.Fatal("an automatic checkpoint appeared as a manual activity", row.ID)
		}
	}
	// A pre-upgrade conversation can contain both kinds of encrypted checkpoint.
	// Only its manual boundary should appear after reopening without the new metadata.
	pending, manual := startManualCompact(t, f)
	close(manual.release)
	result := finishManualCompact(t, pending)
	if result.err != nil || !result.result.Compacted || result.result.ThroughTurnID != turn.ID {
		t.Fatal("could not establish mixed checkpoint history", result.err)
	}
	if _, err := f.db.Exec("UPDATE ai_context_checkpoints SET is_manual=NULL,manual_duration_ms=NULL WHERE conversation_id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE ai_conversations SET compaction_usage=compaction_usage-'operation'-'manual_checkpoint_id' WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	mixed, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(mixed) != len(duringAuto) {
		t.Fatal("mixed checkpoint history lost its ordinary turns", err)
	}
	for _, row := range mixed {
		if (row.ManualCompactionActivity != nil) != (row.ID == turn.ID) {
			t.Fatal("legacy read misclassified the checkpoint anchored on turn", row.ID)
		}
	}
	var untouched int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1 AND is_manual IS NULL AND manual_duration_ms IS NULL", f.conversation).Scan(&untouched); err != nil || untouched != 3 {
		t.Fatal("reading legacy activities modified encrypted checkpoint metadata", untouched, err)
	}
}

func TestRecentProjectionBoundsOutputAndPreservesUnknownReceipt(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"execution_id": "79", "status": "unknown",
		"result": map[string]any{"outcome_known": false, "stdout": strings.Repeat("irrelevant observations ", 4000), "exit_code": -1},
	})
	turn := Turn{
		Input: "inspect", Output: "beforeafter", Status: "interrupted", ReasoningSummary: "public-reasoning-marker",
		Tools:        []ToolView{{ID: 1, CallID: "call-A", Name: "read", Status: "interrupted", Arguments: json.RawMessage(`{"session_id":"34","command":"private-argument"}`), Result: raw}},
		Segments:     []Segment{{Type: "text", Text: "before"}, {Type: "tool", ToolID: 1}, {Type: "user_message", MessageID: 2}, {Type: "text", Text: "after"}},
		UserMessages: []UserMessage{{ID: 2, Mode: "steer", Status: "included", Content: "keep my correction"}},
		native:       json.RawMessage(`{"encrypted_content":"private-state"}`),
	}
	recent := recentHistoryTurn(turn)
	var record struct {
		Status   string
		Messages []transcriptEntry
	}
	if err := json.Unmarshal(recent.recentTranscript, &record); err != nil || len(record.Messages) != 5 ||
		len(recent.recentTranscript) > 4000 || len(turn.Tools[0].Result) <= 4000 || len(recent.native) != 0 {
		t.Fatalf("partial or unbounded projection: %v", err)
	}
	for i, want := range []struct{ role, text string }{
		{"user", "inspect"}, {"assistant", "before"}, {"tool", ""}, {"user", "keep my correction"}, {"assistant", "after"},
	} {
		if got := record.Messages[i]; got.Role != want.role || got.Text != want.text {
			t.Fatal("changed chronological role or text", i, got.Role, got.Text)
		}
	}
	tool := record.Messages[2]
	if record.Status != "interrupted" || record.Messages[3].Source != "steering" || tool.CallID != "call-A" || tool.Target["session_id"] != 34 {
		t.Fatal("changed turn status, steering provenance or tool identity")
	}
	for _, fact := range []string{"context_compacted", `"execution_id":"79"`, `"outcome_known":false`, `"exit_code":-1`} {
		if !strings.Contains(string(tool.Result), fact) {
			t.Fatal("lost receipt fact", fact)
		}
	}
	if strings.Contains(string(recent.recentTranscript), "private-") || strings.Contains(string(recent.recentTranscript), "public-reasoning-marker") {
		t.Fatal("projected history included reasoning or private arguments")
	}
}

func TestRecentTranscriptMarksExecutionNotificationAndMissingResult(t *testing.T) {
	turn := Turn{ID: 4, Source: "execution", TriggerExecutionID: 38, Input: "Background activity ended.", Status: "failed", Error: "disconnected",
		Tools: []ToolView{{ID: 2, Name: "inspect", Status: "interrupted"}}, Output: "partial visible report"}
	record := string(recentHistoryTurn(turn).recentTranscript)
	for _, fact := range []string{`"original_role":"platform"`, `"trigger_execution_id":"38"`, "disconnected", "Effects are unknown", "partial visible report"} {
		if !strings.Contains(record, fact) {
			t.Fatal("missing notification or incomplete receipt fact", fact)
		}
	}
	if strings.Contains(record, `"original_role":"user"`) {
		t.Fatal("background receipt impersonated a genuine user request")
	}
}

func TestCompactionKeepsSteeringReceivedDuringNoToolReply(t *testing.T) {
	f := newBackgroundFixture(t)
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0; UPDATE ai_models SET max_context_tokens=7000, compaction_percent=50"); err != nil {
		t.Fatal(err)
	}
	run, done, reply := startMessageRun(t, f)
	const correction = "Use the revised document name."
	submitMessage(t, f, run.turn.ID, "steer", correction)
	reply.reply <- "data: " + `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Initial response."}]}],"usage":{"input_tokens":3700,"output_tokens":20}}}` + "\n\n"
	summary := f.next(t)
	if !strings.Contains(string(summary.body), contextCompactionPrompt) || !strings.Contains(string(summary.body), correction) {
		t.Fatal("expected ongoing-turn compaction with the adopted correction")
	}
	close(summary.release)
	next := f.next(t)
	var req struct {
		Input []struct{ Role, Content string }
	}
	if err := json.Unmarshal(next.body, &req); err != nil || len(req.Input) == 0 {
		t.Fatal("invalid continued request", err)
	}
	last := req.Input[len(req.Input)-1]
	if last.Role != "user" || last.Content != correction {
		t.Fatal("no-tool compaction lost the adopted correction's original role")
	}
	close(next.release)
	if turn := messageTurn(t, done); turn.Status != "completed" {
		t.Fatal(turn.Error)
	}
}

func TestSummaryRetainsToolDefinitionsWithoutDispatchingCalls(t *testing.T) {
	f := newBackgroundFixture(t)
	_, first, initial := startMessageRun(t, f)
	close(initial.release)
	if turn := messageTurn(t, first); turn.Status != "completed" {
		t.Fatal(turn.Error)
	}
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=90000; UPDATE ai_turns SET usage=jsonb_build_object('context_tokens',86000)"); err != nil {
		t.Fatal(err)
	}
	_, done, summary := startMessageRun(t, f)
	var before, after struct {
		Input []json.RawMessage
		Tools json.RawMessage
	}
	if err := json.Unmarshal(initial.body, &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(summary.body, &after); err != nil {
		t.Fatal(err)
	}
	if len(before.Tools) == 0 || string(before.Tools) != string(after.Tools) || len(after.Input) <= len(before.Input) ||
		!strings.Contains(string(before.Input[0]), historyCheckpointInstructions) ||
		!strings.Contains(string(after.Input[len(after.Input)-1]), contextCompactionTask) {
		t.Fatal("summary lost the ordinary tools, fixed guidance, or final task")
	}
	for i := range before.Input {
		if string(before.Input[i]) != string(after.Input[i]) {
			t.Fatalf("summary changed ordinary prefix item %d", i)
		}
	}
	summary.reply <- "data: " + `{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"memory_read","call_id":"forbidden","arguments":"{}"}]}}` + "\n\n"
	turn := messageTurn(t, done)
	if turn.Status != "failed" || len(turn.Tools) != 0 || turn.Usage.Compacted || f.calls.Load() != 2 {
		t.Fatal("summary tool call was accepted, dispatched or retried", turn.Status, turn.Error)
	}
}
