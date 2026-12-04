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
)

func TestDisplayReasoningTiming(t *testing.T) {
	start := time.UnixMilli(1000)
	segments := []Segment{newDisplaySegment(Event{Type: "reasoning", Text: "thinking"}, start)}
	finishReasoning(segments, start.Add(1500*time.Millisecond))
	finishReasoning(segments, start.Add(5*time.Second))
	if segments[0].DurationMS != 1500 {
		t.Fatal("duration must freeze at the first transition")
	}
	encoded, _ := json.Marshal(segments)
	var loaded []Segment
	if err := json.Unmarshal(encoded, &loaded); err != nil || loaded[0].DurationMS != 1500 {
		t.Fatal("timing did not survive persisted JSON")
	}
	legacy := []Segment{{Type: "reasoning", Text: "old"}}
	finishReasoning(legacy, time.Now())
	if legacy[0].DurationMS != 0 {
		t.Fatal("legacy records must not acquire fabricated timing")
	}
	finishReasoning(nil, time.Now())
}

func TestDisplayRestoresOnlyMarkedHistoricalSummaries(t *testing.T) {
	for _, status := range []string{"running", "completed", "interrupted", "cancelled", "failed"} {
		turn := Turn{Status: status, ReasoningSummary: "private legacy column", Segments: []Segment{
			{Type: "reasoning", Text: "private old reasoning"},
			{Type: "reasoning", Text: "private unknown state", SummaryState: "unknown"},
			{Type: "reasoning", Text: "public", SummaryState: "streaming"},
			{Type: "tool", ToolID: 12},
			{Type: "reasoning", Text: " update", SummaryState: "done"},
			{Type: "text", Text: "answer"},
		}}
		turn.restoreDisplay()
		turn.restoreSummaryState()
		raw, _ := json.Marshal(turn)
		portable := portableHistory("responses", turn)
		if strings.Contains(string(raw)+string(portable), "private") || turn.ReasoningSummary != "public update" ||
			len(turn.Segments) != 4 || turn.Segments[1].ToolID != 12 || !strings.Contains(string(portable), "answer") {
			t.Fatal("unsafe or incomplete historical display", status)
		}
		if (status == "running" || status == "interrupted") && turn.Output != "answer" {
			t.Fatal("lost checkpointed assistant text")
		}
		if status == "interrupted" && turn.Segments[0].SummaryState != "partial" {
			t.Fatal("earlier partial summary appeared live after interruption")
		}
	}
	legacy := Turn{Status: "completed", Output: "answer", ReasoningSummary: "unattributed"}
	legacy.restoreDisplay()
	if legacy.ReasoningSummary != "" || legacy.Output != "answer" {
		t.Fatal("legacy rows without segments may display only their answer")
	}
}

func TestStopPreventsStaleThinkingSnapshotAndReplay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	display := liveDisplay{phase: "reasoning", runDone: ctx.Done()}
	display.thinking.WriteString("original")
	display.journal.publish(&Event{Type: "thinking", Text: "original"})
	display.segments = []Segment{{Type: "reasoning", Text: "summary", SummaryState: "done"}}
	turn := Turn{Status: "running"}
	display.snapshot(&turn)
	if turn.Phase != "reasoning" || turn.Sequence == nil || turn.PublicThinking == "" {
		t.Fatal("live snapshot missing")
	}
	cancel()
	display.snapshot(&turn)
	events, _ := (&TurnSubscription{display: &display}).Read(0)
	if turn.Phase != "stopped" || turn.Sequence != nil || turn.PublicThinking != "" || len(events) != 1 || events[0].Type != "sync" {
		t.Fatal("cancelled run restored a live presentation before the final database write")
	}
}

func TestDisplayKeepsCompletedSummaryPartsSeparate(t *testing.T) {
	display := liveDisplay{}
	now := time.UnixMilli(1000)
	for _, e := range []Event{
		{Type: "reasoning", Text: "A", SummaryState: "streaming"},
		{Type: "reasoning", Text: "B", SummaryState: "done"},
		{Type: "reasoning", Text: "C", SummaryState: "done"},
	} {
		display.appendText(e, now)
	}
	if len(display.segments) != 2 || display.segments[0].Text != "AB" || display.segments[1].Text != "C" {
		t.Fatal("adjacent provider summary parts merged")
	}
}

func TestProviderTimingAndUsageAggregation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, fixture("chat-completions"))
	}))
	defer server.Close()
	model := Model{Protocol: "chat-completions", BaseURL: server.URL, Model: "fixture", MaxOutputTokens: 4096}
	result, err := callProvider(context.Background(), server.Client(), model, nil, "hello", func(Event) error { return nil })
	if err != nil || result.usage.ModelDurationMS < 20 {
		t.Fatalf("request timing missing: %v, %+v", err, result.usage)
	}
	var total Usage
	addUsage(&total, result.usage)
	addUsage(&total, result.usage)
	if total.ModelDurationMS != result.usage.ModelDurationMS*2 || total.OutputTokens != result.usage.OutputTokens*2 {
		t.Fatal("all requests must use the same token/time aggregation boundary")
	}
}
