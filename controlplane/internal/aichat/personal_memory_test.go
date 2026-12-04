package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
)

type snapshotEntries []memory.Entry

func (entries snapshotEntries) VisitPersonalSnapshot(_ context.Context, _ *auth.User, visit func(memory.Entry) bool) error {
	for _, entry := range entries {
		if !visit(entry) {
			break
		}
	}
	return nil
}

func TestPersonalMemorySnapshotBudgetAndRequestPlacement(t *testing.T) {
	entries := snapshotEntries{{ID: 41, Summary: "第一条", Body: strings.Repeat("详情", 80)}, {ID: 42, Summary: "第二条", Body: "详情乙"}}
	full, err := renderPersonalMemory(t.Context(), entries, nil, 2000)
	if err != nil || !strings.Contains(full, "详情乙") || !strings.Contains(full, `"id":"41"`) {
		t.Fatal(full, err)
	}
	near := personalMemoryCost(full) - 1
	summaries, err := renderPersonalMemory(t.Context(), entries, nil, near)
	if err != nil || strings.Contains(summaries, "详情") || !strings.Contains(summaries, `"id":"42"`) {
		t.Fatal(summaries, err)
	}
	if none, err := renderPersonalMemory(t.Context(), entries, nil, personalMemoryCost(summaries)-1); err != nil || none != "" {
		t.Fatal("partial summaries would be misleading", none, err)
	}
	if personalMemoryForModel(full, Model{MaxContextTokens: 10}) != "" || personalMemoryBudget(Model{MaxContextTokens: 1_000_000}) != 10000 {
		t.Fatal("personal memory exceeded a model budget")
	}
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		model := Model{Protocol: protocol, SystemPrompt: "SYSTEM", MaxOutputTokens: 100}
		history := []Turn{{Input: contextSummaryNotice, Output: "HISTORY"}}
		trace := json.RawMessage(`{"role":"assistant","content":"TRACE"}`)
		options := requestOptions{personalMemory: full, items: []json.RawMessage{trace}}
		_, body, err := buildRequest(model, history, "CURRENT", options)
		if err != nil {
			t.Fatal(err)
		}
		field, offset := "messages", 1
		if protocol == "responses" {
			field = "input"
		}
		if protocol == "anthropic" {
			offset = 0
			if !strings.HasPrefix(body["system"].(string), "SYSTEM") {
				t.Fatal(body)
			}
		}
		messages := body[field].([]json.RawMessage)
		for i, want := range []string{personalMemoryNotice, "HISTORY", "CURRENT", "TRACE"} {
			if !strings.Contains(string(messages[i+offset]), want) {
				t.Fatalf("%s misplaced %s: %s", protocol, want, messages[i+offset])
			}
		}
		if got := estimateContext(model, history, "CURRENT", options) - estimateContext(model, history, "CURRENT", requestOptions{items: options.items}); got != personalMemoryCost(full) {
			t.Fatalf("%s did not count the snapshot: %d", protocol, got)
		}
	}
}

func TestPersonalMemorySnapshotRefreshesAfterIdle(t *testing.T) {
	f := newBackgroundFixture(t)
	memories := memory.New(f.db, f.service.ids, f.audit)
	f.service.WithMemory(memories)
	ctx := t.Context()
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=64000"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	save := func(input memory.SaveInput) memory.Entry {
		t.Helper()
		outcome, err := memories.Save(ctx, f.actor, input, memory.Source{Kind: "manual"})
		if err != nil {
			t.Fatal(err)
		}
		return outcome.Entry
	}
	initial := save(memory.SaveInput{Kind: memory.Personal, Summary: "stable-personal-code-original", Body: "private snapshot body"})
	request := func(want, absent string) Turn {
		t.Helper()
		run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Answer briefly")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan Turn, 1)
		go func() { done <- run.Execute(func(Event) error { return nil }) }()
		observed := f.next(t)
		if body := string(observed.body); strings.Count(body, personalMemoryNotice) != 1 || !strings.Contains(body, want) || strings.Contains(body, absent) {
			t.Fatal("wrong snapshot representation")
		}
		return awaitPersonalMemoryTurn(t, done, observed.release)
	}
	first := request(initial.Summary, "stable-personal-code-revised")
	if first.Status != "completed" {
		t.Fatal(first.Error)
	}
	updated := save(memory.SaveInput{ID: initial.ID, Version: initial.Version, Kind: memory.Personal, Summary: "stable-personal-code-revised"})
	second := request(initial.Summary, updated.Summary)
	if _, err := f.db.Exec("UPDATE ai_turns SET finished_at=now()-interval '1 hour' WHERE id=$1", second.ID); err != nil {
		t.Fatal(err)
	}
	third := request(updated.Summary, initial.Summary)
	if third.Status != "completed" {
		t.Fatal(third.Error)
	}
	for _, turn := range []Turn{first, second, third} {
		var native []byte
		if err := f.db.QueryRow("SELECT encrypted_native FROM ai_turns WHERE id=$1", turn.ID).Scan(&native); err != nil {
			t.Fatal(err)
		}
		plain, err := f.service.vault.Open(fmt.Sprintf("ai-turn:%d", turn.ID), native)
		if err != nil || strings.Contains(string(plain), personalMemoryNotice) || strings.Contains(string(plain), initial.Summary) {
			t.Fatal("snapshot persisted in transcript", err)
		}
	}
}

func awaitPersonalMemoryTurn(t *testing.T, done <-chan Turn, release chan struct{}) Turn {
	t.Helper()
	close(release)
	select {
	case turn := <-done:
		return turn
	case <-time.After(10 * time.Second):
		t.Fatal("turn did not finish")
		return Turn{}
	}
}
