package aichat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func contextReportToolResponse(callID string, input, output, cached int) string {
	return fmt.Sprintf("data: "+`{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":%q,"name":"asset_list","arguments":"{}"}],"usage":{"input_tokens":%d,"output_tokens":%d,"input_tokens_details":{"cached_tokens":%d}}}}`+"\n\n", callID, input, output, cached)
}

func checkContextReport(t *testing.T, run *Run, report *ContextReport, index, tokens int) {
	t.Helper()
	if report == nil || report.RequestIndex != index || report.ContextTokens != tokens ||
		report.ModelID != run.model.ID || report.ModelVersion != run.model.Version {
		t.Fatalf("expected request %d, %d tokens, model %d version %d; got %+v",
			index, tokens, run.model.ID, run.model.Version, report)
	}
}

func TestContextReportDuringToolCallsAndCompaction(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=90000"); err != nil {
		t.Fatal(err)
	}
	_, priorDone, initial := startMessageRun(t, f)
	initial.reply <- strings.Replace(fixtureCompletedResponse("Earlier reply"), `"output":[`, `"usage":{"input_tokens":600,"output_tokens":8},"output":[`, 1)
	prior := messageTurn(t, priorDone)
	compacted, summary := startManualCompact(t, f)
	close(summary.release)
	result := finishManualCompact(t, compacted)
	if result.err != nil || !result.result.Compacted || result.result.ThroughTurnID != prior.ID {
		t.Fatal("missing initial manual checkpoint", result)
	}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Inspect the test inventory")
	if err != nil {
		t.Fatal(err)
	}
	// Pause the sender on each usage event so the test reads the same moment
	// through the live stream, reconnect journal, history reload, and database.
	events := make(chan Event, 32)
	proceed := make(chan struct{})
	done := make(chan Turn, 1)
	go func() {
		done <- run.Execute(func(e Event) error {
			select {
			case events <- e:
			case <-ctx.Done():
				return ctx.Err()
			}
			if e.Type == "cache_usage" {
				select {
				case <-proceed:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		})
	}()
	nextEvent := func() Event {
		t.Helper()
		select {
		case event := <-events:
			return event
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for the next live turn event")
			return Event{}
		}
	}
	first := f.next(t)
	start := nextEvent()
	history, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(history) != 2 || start.Type != "start" || start.Turn == nil ||
		start.Turn.Usage.ContextReport != nil || history[1].Usage.ContextReport != nil ||
		history[0].ManualCompaction == nil || history[0].ManualCompaction.ContextTokens != result.result.Usage.ContextTokens {
		t.Fatal("start/reload lost the previous checkpoint estimate before the first actual provider report", err)
	}
	sub, err := f.service.SubscribeTurn(ctx, f.actor, f.conversation, run.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	first.reply <- contextReportToolResponse("inspect-1", 712, 3, 12)

	check := func(wantIndex, wantTokens int, cache CacheStats, expectTool bool) {
		t.Helper()
		sawTool := false
		event := nextEvent()
		for event.Type != "cache_usage" {
			if event.Type == "tool" && event.Tool != nil && event.Tool.Status == "completed" {
				sawTool = true
			}
			event = nextEvent()
		}
		if sawTool != expectTool || event.CacheUsage == nil || event.CacheUsage.Turn != cache {
			t.Fatalf("unexpected tool timing or cache counters at request %d: tool=%v cache=%+v", cache.Requests, sawTool, event.CacheUsage)
		}
		expectedConversation := cache
		expectedConversation.Requests += 2 // Earlier ordinary reply and the manual summary.
		if event.CacheUsage.Conversation != expectedConversation {
			t.Fatalf("conversation cache totals crossed the turn boundary incorrectly: got %+v, want %+v", event.CacheUsage.Conversation, expectedConversation)
		}
		checkContextReport(t, run, event.CacheUsage.ContextReport, wantIndex, wantTokens)
		batch, _ := sub.Read(event.Sequence - 1)
		replay, _ := sub.Read(event.Sequence - 1)
		if len(batch) != 1 || !reflect.DeepEqual(batch, replay) || batch[0].Type != event.Type ||
			batch[0].TurnID != run.turn.ID || !reflect.DeepEqual(batch[0].CacheUsage, event.CacheUsage) {
			t.Fatal("reconnecting did not replay the same identified usage frame")
		}
		rows, err := f.service.Turns(ctx, f.actor, f.conversation)
		if err != nil || len(rows) != 2 || rows[1].Status != "running" {
			t.Fatal("running history missing while provider event was on the wire", err)
		}
		checkContextReport(t, run, rows[1].Usage.ContextReport, wantIndex, wantTokens)
		var raw []byte
		var persisted Usage
		if err := f.db.QueryRow("SELECT usage FROM ai_turns WHERE id=$1", run.turn.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &persisted); err != nil || persisted.CacheStats == nil || *persisted.CacheStats != cache {
			t.Fatal("live counters differ from the persisted turn", err)
		}
		checkContextReport(t, run, persisted.ContextReport, wantIndex, wantTokens)
		t.Logf("sequence=%d requests=%d latest_ordinary=%d context_tokens=%d cache_input=%d cache_read=%d completed_tool_since_previous=%t",
			event.Sequence, cache.Requests, wantIndex, wantTokens, cache.InputTokens, cache.ReadTokens, sawTool)
		proceed <- struct{}{}
	}
	check(1, 715, CacheStats{Requests: 1, ReportedRequests: 1, InputTokens: 712, ReadTokens: 12}, false)
	second := f.next(t)
	if !strings.Contains(string(second.body), "inspect-1") || strings.Contains(string(second.body), contextCompactionTask) {
		t.Fatal("second request must be an ordinary continuation with the first tool result")
	}
	second.reply <- contextReportToolResponse("inspect-2", 86000, 7, 100)
	cache := CacheStats{Requests: 2, ReportedRequests: 2, InputTokens: 86712, ReadTokens: 112}
	check(2, 86007, cache, true)
	auto := f.next(t)
	if !strings.Contains(string(auto.body), contextCompactionTask) || !strings.Contains(string(auto.body), "inspect-2") {
		t.Fatal("expected automatic in-turn compression after the second tool result")
	}
	auto.reply <- strings.Replace(fixtureCompletedResponse(fixtureHandoff("Inventory accounted for")), `"output":[`,
		`"usage":{"input_tokens":500,"output_tokens":11,"input_tokens_details":{"cached_tokens":20}},"output":[`, 1)
	cache.Requests++
	cache.ReportedRequests++
	cache.InputTokens += 500
	cache.ReadTokens += 20
	check(2, 86007, cache, true)
	continued := f.next(t)
	close(continued.release) // Ordinary response with no reported token counts.
	cache.Requests++
	check(2, 86007, cache, false)
	final := messageTurn(t, done)
	if final.Status != "completed" || len(final.Tools) != 2 || final.Usage.ModelRequests != 4 {
		t.Fatalf("ordinary completion or tool history lost: status=%s calls=%d", final.Status, final.Usage.ModelRequests)
	}
	checkContextReport(t, run, final.Usage.ContextReport, 2, 86007)
	history, err = f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(history) != 2 || history[0].ManualCompaction == nil {
		t.Fatal("final history lost the prior checkpoint boundary", err)
	}
	checkContextReport(t, run, history[1].Usage.ContextReport, 2, 86007)
}

func TestContextReportOnlyReplacedByFullyMeteredTerminalResponse(t *testing.T) {
	for _, tc := range []struct {
		name, wire, status string
		index, tokens      int
	}{
		{"failed with counts", `data: {"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":80,"output_tokens":4}}}`, "failed", 2, 84},
		{"incomplete with counts", `data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":91,"output_tokens":0}}}`, "failed", 2, 91},
		{"partial usage", `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":99}}}`, "completed", 1, 715},
		{"truncated stream", `data: {"type":"response.output_text.delta","delta":"partial"}`, "failed", 1, 715},
		{"http error", "", "failed", 1, 715},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			run, done, first := startMessageRun(t, f)
			first.reply <- contextReportToolResponse("inspect", 712, 3, 12)
			second := f.next(t)
			if tc.wire == "" {
				second.httpError <- http.StatusBadGateway
			} else {
				second.reply <- tc.wire + "\n\n"
			}
			final := messageTurn(t, done)
			if final.Status != tc.status || final.Usage.ModelRequests != 2 {
				t.Fatalf("expected two model requests ending %s, got %s: %s", tc.status, final.Status, final.Error)
			}
			checkContextReport(t, run, final.Usage.ContextReport, tc.index, tc.tokens)
			rows, err := f.service.Turns(t.Context(), f.actor, f.conversation)
			if err != nil || len(rows) != 1 {
				t.Fatal("terminal history missing", err)
			}
			checkContextReport(t, run, rows[0].Usage.ContextReport, tc.index, tc.tokens)
		})
	}
}

func TestContextReportUsesCompleteProtocolCounts(t *testing.T) {
	chat := fixture("chat-completions")
	claude := fixture("anthropic")
	for _, tc := range []struct {
		name     string
		protocol string
		stream   string
		tokens   int
		status   string
	}{
		{"chat includes cache", "chat-completions", chat, 1712, "completed"},
		{"chat usage without terminator", "chat-completions", strings.Replace(chat, "data: [DONE]", "", 1), 0, "failed"},
		{"anthropic separate cache", "anthropic", claude, 1912, "completed"},
		{"anthropic fully cached input", "anthropic", strings.Replace(claude, `"input_tokens":200`, `"input_tokens":0`, 1), 1712, "completed"},
		{"anthropic missing cache count", "anthropic", strings.Replace(claude, `,"cache_creation_input_tokens":200`, "", 1), 0, "completed"},
		{"anthropic opening output is not final", "anthropic", strings.Replace(claude, `"output_tokens":12`, `"output_tokens":null`, 1), 0, "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			if _, err := f.db.Exec("UPDATE ai_models SET protocol=$1", tc.protocol); err != nil {
				t.Fatal(err)
			}
			run, done, request := startMessageRun(t, f)
			request.reply <- tc.stream
			turn := messageTurn(t, done)
			if turn.Status != tc.status {
				t.Fatalf("turn status %s, want %s: %s", turn.Status, tc.status, turn.Error)
			}
			if tc.tokens > 0 {
				checkContextReport(t, run, turn.Usage.ContextReport, 1, tc.tokens)
			} else if turn.Usage.ContextReport != nil {
				t.Fatalf("incomplete or unterminated count published as actual: %+v", turn.Usage.ContextReport)
			}
		})
	}
}
