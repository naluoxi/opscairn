package aichat

import (
	"strings"
	"testing"
)

func TestCompactionThreshold(t *testing.T) {
	for _, c := range []struct{ limit, percent, want int }{
		{0, 60, 0}, {4001, 0, 3601}, {4001, 90, 3601}, {4001, 50, 2001},
		{1050000, 10, 105000}, {101, 1, 2}, {2147483647, 99, 2126008811},
	} {
		if got := compactionThreshold(c.limit, c.percent); got != c.want {
			t.Errorf("%d at %d%% = %d, want %d", c.limit, c.percent, got, c.want)
		}
	}
}

func TestModelCompactionPercentChangesTrigger(t *testing.T) {
	f := newBackgroundFixture(t)
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0; UPDATE ai_models SET max_context_tokens=40001"); err != nil {
		t.Fatal(err)
	}
	// Prior usage plus the new one-token question is over 50%, below 90%.
	for _, percent := range []int{90, 90, 50} {
		if _, err := f.db.Exec("UPDATE ai_models SET compaction_percent=$1", percent); err != nil {
			t.Fatal(err)
		}
		r, err := f.service.Start(t.Context(), f.actor, f.token, f.conversation, "X")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan Turn, 1)
		go func() { done <- r.Execute(func(Event) error { return nil }) }()
		first := f.next(t)
		compact := strings.Contains(string(first.body), contextCompactionPrompt)
		close(first.release)
		if compact {
			close(f.next(t).release)
		}
		turn := messageTurn(t, done)
		if compact != (percent == 50) || turn.Status != "completed" || turn.Usage.Compacted != compact {
			t.Fatalf("percent=%d compact=%t status=%s", percent, compact, turn.Status)
		}
		if _, err := f.db.Exec("UPDATE ai_turns SET usage='{\"context_tokens\":20000}' WHERE id=$1", turn.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// An early target can be smaller than even the first request. Without any
// history to compact it must not prevent that request from being sent.
func TestCompactionPercentAllowsFirstInputBelowSafetyLimit(t *testing.T) {
	r := Run{model: Model{MaxContextTokens: 40000, CompactionPercent: 1}}
	result := providerResult{}
	result.usage.ContextTokens = 1200
	if err := r.compact(&requestOptions{}, &result, func(Event) error { t.Fatal("unexpected compaction"); return nil }); err != nil {
		t.Fatal(err)
	}
}
