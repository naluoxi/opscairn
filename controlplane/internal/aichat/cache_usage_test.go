package aichat

import (
	"encoding/json"
	"testing"
)

func TestCacheUsageNormalizesOnlyCompleteReports(t *testing.T) {
	open := func(raw string) Usage { return openAIUsage(json.RawMessage(raw), true) }
	anthropic := func(raw string) Usage { return anthropicUsage(json.RawMessage(raw)) }
	var aggregate CacheStats
	for _, usage := range []Usage{
		open(`{"input_tokens":1000,"output_tokens":10,"input_tokens_details":{"cached_tokens":300,"cache_write_tokens":200}}`),
		anthropic(`{"input_tokens":250,"cache_read_input_tokens":50,"cache_creation_input_tokens":100}`),
		open(`{"input_tokens":100,"input_tokens_details":{"cached_tokens":0}}`),
		open(`{"input_tokens":100}`),
		open(`{"input_tokens":100,"input_tokens_details":{"cached_tokens":null}}`),
		anthropic(`{"input_tokens":250,"cache_read_input_tokens":50}`),
	} {
		usage.cacheFinal = true
		aggregate.add(cacheSample(usage))
	}
	if want := (CacheStats{InputTokens: 1500, ReadTokens: 350, ReportedRequests: 3, Requests: 6}); aggregate != want {
		t.Fatalf("got %#v, want %#v", aggregate, want)
	}
	usage := anthropic(`{"input_tokens":250,"cache_read_input_tokens":50,"cache_creation_input_tokens":100}`)
	if stats := cacheSample(usage); stats.ReportedRequests != 0 || stats.Requests != 1 {
		t.Fatal("included an opening usage event from an incomplete request")
	}
}

func TestCacheUsageJournalUsesAbsoluteSnapshots(t *testing.T) {
	display := &liveDisplay{}
	sub := &TurnSubscription{display: display, turn: 27}
	update := &CacheUpdate{Turn: CacheStats{ReadTokens: 1, Requests: 2}, Conversation: CacheStats{ReadTokens: 50, Requests: 9}}
	event := Event{Type: "cache_usage", TurnID: 27, CacheUsage: update}
	display.cache = update
	display.journal.publish(&event)
	first, _ := sub.Read(0)
	replay, _ := sub.Read(0)
	var view Turn
	display.snapshot(&view)
	if len(first) != 1 || len(replay) != 1 || first[0] != replay[0] || first[0].CacheUsage != update ||
		*view.Usage.CacheStats != update.Turn || *view.ConversationCache != update.Conversation {
		t.Fatal("usage snapshot and replay disagreed")
	}
}
