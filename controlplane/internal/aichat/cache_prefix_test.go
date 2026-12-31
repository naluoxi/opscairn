package aichat

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestCatalogAndAstraSlidingBreakpoints(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			m := Model{Protocol: protocol, Model: "gpt-6.3-astra", BaseURL: "https://api.openai.com/v1", SystemPrompt: "public"}
			r := Run{turn: Turn{Source: "user", ExecutionMode: operation.RequestApproval}, toolVersion: aitools.LatestExecutionVersion, model: m}
			r.applyWorkspacePrompt()
			var prev requestWindow
			var tools []byte
			var history []Turn
			for i := 0; i < 5; i++ {
				if i == 2 {
					r.turn.ExecutionMode = operation.FullAccess
					r.turn.Images = []Image{{ID: 12345, MediaType: "image/png", Data: "AA=="}}
					r.turn.libraryText = "Image 1 library_id=12345."
				}
				opt := r.initialOptions()
				_, b, err := buildRequest(r.model, history, historyInput(r.turn)+"sample", opt)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(b["tools"])
				if i > 0 && !bytes.Equal(tools, raw) || bytes.Contains(raw, []byte("12345")) {
					t.Fatal("unstable schema")
				}
				tools = raw
				shape := shapeOf(b)
				change := prev.observe(1, shape)
				if protocol == "responses" {
					if len(shape.marks) != min(i+1, 3) || b["prompt_cache_options"] == nil {
						t.Fatalf("marks %v", shape.marks)
					}
					if i > 0 && !bytes.HasPrefix([]byte(change), []byte("append:")) {
						t.Fatalf("history changed at %s", change)
					}
				} else if len(shape.marks) > 0 || b["prompt_cache_options"] != nil {
					t.Fatal("Astra-only directive")
				}
				turn := r.turn
				turn.libraryText += "sample"
				turn.native, _ = json.Marshal(nativeHistory{Version: 1, Items: []json.RawMessage{json.RawMessage(`{"role":"assistant","content":"done"}`)}})
				history = append(history, turn)
			}
			for _, other := range []Model{{Protocol: protocol, Model: m.Model, BaseURL: "https://example.org/v1"}, {Protocol: protocol, Model: "other", BaseURL: m.BaseURL}} {
				_, b, _ := buildRequest(other, nil, "sample", r.initialOptions())
				data, _ := json.Marshal(b)
				if bytes.Contains(data, []byte("prompt_cache_")) {
					t.Fatal("unsupported endpoint received cache directive")
				}
			}
		})
	}
}

func TestInterruptedPrefixOnlyReplaysCompletePairs(t *testing.T) {
	m := Model{ID: 1, Version: 2, Protocol: "responses"}
	turn := Turn{ModelID: 1, ModelVersion: 2, Status: "cancelled", Tools: []ToolView{{CallID: "a", Name: "paired"}, {CallID: "b", Name: "unconfirmed"}}}
	turn.native = json.RawMessage(`{"version":1,"items":[{"type":"function_call","call_id":"a","name":"paired","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":"ok"}]}`)
	items, err := historyItems(m.Protocol, interruptedHistory(m, turn))
	if err != nil || len(items) != 3 || !bytes.Contains(items[2], []byte("unconfirmed")) || bytes.Contains(items[2], []byte("paired")) || !bytes.Contains(items[2], []byte("cancelled")) {
		t.Fatal("inconsistent interruption")
	}
	m.Version++
	if bytes.Contains(interruptedHistory(m, turn), []byte("function_call")) {
		t.Fatal("cross-model native state")
	}
	m.Version--
	turn.native = json.RawMessage(`{"version":1,"items":[{"type":"function_call","call_id":"a"}]}`)
	if bytes.Contains(interruptedHistory(m, turn), []byte("function_call")) {
		t.Fatal("unpaired call replayed")
	}
}

func TestTraceWindowAndCost(t *testing.T) {
	var w requestWindow
	a := requestShape{items: []digest{{1}}, count: 1}
	if w.observe(1, a) != "cold" || w.observe(1, a) != "identical" {
		t.Fatal("baseline")
	}
	a.messages[0] = 1
	a.items = []digest{{2}}
	if w.observe(1, a) != "item:1" {
		t.Fatal("item")
	}
	a.tools[0] = 1
	if w.observe(1, a) != "tools" {
		t.Fatal("catalog")
	}
	u := Usage{Reported: true, CacheReadReported: true, CacheWriteReported: true, InputTokens: 132143, CacheReadTokens: 13074, CacheWriteTokens: 119066, OutputTokens: 201}
	m := Model{Protocol: "responses", Model: "gpt-6.3-astra", BaseURL: "https://api.openai.com/v1"}
	if standardCost(m, u) != "1.2039536" {
		t.Fatal(standardCost(m, u))
	}
	u.CacheWriteReported = false
	if standardCost(m, u) != "unknown" {
		t.Fatal("guessed unreported cost")
	}
}

func TestOfflineWorkspaceKeepsCatalogAndRejectsFallback(t *testing.T) {
	f := newBackgroundFixture(t)
	run, err := f.service.Start(t.Context(), f.actor, f.token, f.conversation, "Use only Workspace")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	first := f.next(t)
	first.reply <- registrationFixture("responses", "workspace_list", "{}")
	last := f.next(t)
	var a, b struct{ Tools json.RawMessage }
	if json.Unmarshal(first.body, &a) != nil || json.Unmarshal(last.body, &b) != nil || !bytes.Equal(a.Tools, b.Tools) || !bytes.Contains(a.Tools, []byte("workspace_list")) || !bytes.Contains(last.body, []byte("workspace_unavailable")) {
		close(last.release)
		t.Fatal("missing availability failure or schema changed")
	}
	last.reply <- registrationFixture("responses", "asset_list", "{}")
	result := <-done
	if len(result.Tools) != 1 || result.Tools[0].Name != "workspace_list" || result.Tools[0].Status != "failed" || result.Status != "failed" {
		t.Fatal("fallback accepted", result.Status, len(result.Tools))
	}
}

func TestStopDuringProviderWaitReplaysSubmittedPrefix(t *testing.T) {
	f := newBackgroundFixture(t)
	done := make(chan Turn, 1)
	start := func(text string) backgroundRequest {
		t.Helper()
		run, err := f.service.Start(t.Context(), f.actor, f.token, f.conversation, text)
		if err != nil {
			t.Fatal(err)
		}
		go func() { done <- run.Execute(func(Event) error { return nil }) }()
		return f.next(t)
	}
	first := start("Check the workspace")
	first.reply <- registrationFixture("responses", "workspace_list", "{}")
	pending := f.next(t)
	if err := f.service.Stop(t.Context(), f.actor, f.conversation, f.token); err != nil {
		t.Fatal(err)
	}
	if turn := <-done; turn.Status != "cancelled" {
		t.Fatal(turn.Status)
	}
	next := start("Describe what happened")
	close(next.release)
	if turn := <-done; turn.Status != "completed" {
		t.Fatal(turn.Status)
	}
	var before, after struct {
		Input []json.RawMessage
		Tools json.RawMessage
	}
	if json.Unmarshal(pending.body, &before) != nil || json.Unmarshal(next.body, &after) != nil || !bytes.Equal(before.Tools, after.Tools) || len(before.Input) >= len(after.Input) {
		t.Fatal("missing interrupted prefix")
	}
	for i, part := range before.Input {
		if !bytes.Equal(part, after.Input[i]) {
			t.Fatalf("interrupted input diverged at item %d", i+1)
		}
	}
	if !bytes.Contains(after.Input[len(before.Input)], []byte("Historical turn status: cancelled")) || bytes.Count(next.body, []byte("workspace_unavailable")) != 1 {
		t.Fatal("missing interruption or duplicated result")
	}
}
