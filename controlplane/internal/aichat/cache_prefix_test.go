package aichat

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestCatalogAndSlidingBreakpoints(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			m := Model{Protocol: protocol, Model: "custom", BaseURL: "https://example.org/v1", CacheMode: "responses-explicit", SystemPrompt: "public"}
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
					t.Fatal("cache directive leaked to a different protocol")
				}
				turn := r.turn
				turn.libraryText += "sample"
				turn.native, _ = json.Marshal(nativeHistory{Version: 1, Items: []json.RawMessage{json.RawMessage(`{"role":"assistant","content":"done"}`)}})
				history = append(history, turn)
			}
			for _, mode := range []string{"", "default"} {
				other := m
				other.CacheMode = mode
				_, b, _ := buildRequest(other, nil, "sample", r.initialOptions())
				data, _ := json.Marshal(b)
				if bytes.Contains(data, []byte("prompt_cache_")) {
					t.Fatal("cache directive without opt-in")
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

func TestTraceWindow(t *testing.T) {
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

func TestConversationCacheKey(t *testing.T) {
	key := func(protocol string, enabled bool, user, model, conversation idgen.ID, token string) string {
		t.Helper()
		r := Run{actor: &auth.User{ID: user}, token: token, conversation: conversation, model: Model{Protocol: protocol, ID: model, UsePromptCacheKey: enabled}}
		_, body, err := buildRequest(r.model, nil, "hello", r.initialOptions())
		if err != nil {
			t.Fatal(err)
		}
		if body["prompt_cache_options"] != nil {
			t.Fatal("key changed retention")
		}
		k, _ := body["prompt_cache_key"].(string)
		return k
	}
	for _, p := range []string{"responses", "chat-completions"} {
		first := key(p, true, 1, 2, 3, "a")
		if len(first) != 64 || first != key(p, true, 1, 2, 3, "b") {
			t.Fatal("unstable conversation key", p)
		}
		if first == key(p, true, 4, 2, 3, "a") || first == key(p, true, 1, 4, 3, "a") || first == key(p, true, 1, 2, 4, "a") {
			t.Fatal("key reused across scopes", p)
		}
		if key(p, false, 1, 2, 3, "a") != "" || key(p, true, 1, 2, 0, "a") != "" {
			t.Fatal("unexpected cache key", p)
		}
	}
	if key("anthropic", true, 1, 2, 3, "a") != "" {
		t.Fatal("Anthropic received a cache key")
	}
}

func TestResponsesCacheLifetime(t *testing.T) {
	for _, ttl := range []string{"30m", "12h"} {
		for _, mode := range []string{"default", "responses-explicit"} {
			m := Model{Protocol: "responses", CacheMode: mode, PromptCacheTTL: ttl}
			_, body, err := buildRequest(m, nil, "question")
			if err != nil {
				t.Fatal(err)
			}
			opts, _ := body["prompt_cache_options"].(map[string]string)
			if opts["mode"] != "implicit" || opts["ttl"] != ttl || body["prompt_cache_key"] != nil || (len(shapeOf(body).marks) > 0) != (mode == "responses-explicit") {
				t.Fatal("lifetime interfered with other options", mode, ttl)
			}
		}
	}
	for _, p := range []string{"responses", "chat-completions", "anthropic"} {
		enabled := true
		in := ModelInput{Name: "test", Model: "test", BaseURL: "https://example.org", MaxOutputTokens: 4096, Protocol: p, CacheMode: "default", UsePromptCacheKey: &enabled}
		if (validateModel(&in) == nil) != (p != "anthropic") {
			t.Fatal("key validation", p)
		}
		in.UsePromptCacheKey = nil
		for _, ttl := range []string{"", "30m", "12h", "1h", "24h"} {
			in.PromptCacheTTL = &ttl
			want := ttl == "" || p == "responses" && (ttl == "30m" || ttl == "12h")
			if (validateModel(&in) == nil) != want {
				t.Fatal("lifetime validation", p, ttl)
			}
		}
	}
}
