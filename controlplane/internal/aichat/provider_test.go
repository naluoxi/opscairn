package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResponsesTerminalFailureRetainsUsageAndReason(t *testing.T) {
	for _, test := range []struct {
		event  string
		reason string
		want   error
	}{
		{"response.incomplete", "max_output_tokens", ErrLimit},
		{"response.incomplete", "content_filter", ErrIncomplete},
		{"response.failed", "", ErrRemote},
	} {
		collector := streamCollector{protocol: "responses", emit: func(Event) error { return nil }}
		raw := fmt.Sprintf(`{"type":%q,"response":{"status":"incomplete","incomplete_details":{"reason":%q},"usage":{"input_tokens":100,"output_tokens":2048,"output_tokens_details":{"reasoning_tokens":2048}}}}`, test.event, test.reason)
		if err := collector.accept([]byte(raw)); !errors.Is(err, test.want) {
			t.Fatalf("terminal cause lost: event=%s reason=%s err=%v", test.event, test.reason, err)
		}
		result := collector.result()
		if !result.usage.Reported || result.usage.InputTokens != 100 || result.usage.OutputTokens != 2048 || collector.complete {
			t.Fatalf("failed response lost reported usage or became complete: %+v", result.usage)
		}
	}
}

func fixture(protocol string) string {
	switch protocol {
	case "responses":
		return `data: {"type":"response.output_text.delta","delta":"hello"}

data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"rs_1","encrypted_content":"opaque-encrypted-blob","summary":[{"type":"summary_text","text":"summary only"}]},{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hello","annotations":[]}]}],"usage":{"input_tokens":1700,"output_tokens":12,"input_tokens_details":{"cached_tokens":1500,"cache_write_tokens":200}}}}

`
	case "chat-completions":
		return `data: {"choices":[{"delta":{"content":"hello","reasoning_content":"private thinking"},"finish_reason":null}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":1700,"completion_tokens":12,"prompt_tokens_details":{"cached_tokens":1500}}}

data: [DONE]

`
	case "anthropic":
		return `data: {"type":"message_start","message":{"usage":{"input_tokens":200,"output_tokens":0,"cache_read_input_tokens":1500,"cache_creation_input_tokens":200}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"provider thinking"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque-"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signature"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque-redacted"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"hello"}}

data: {"type":"content_block_stop","index":2}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}

data: {"type":"message_stop"}

`
	}
	return ""
}

func TestProviderNativeReplayAndCachePrefix(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			requests := make(chan map[string]json.RawMessage, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if protocol == "anthropic" {
					if r.Header.Get("x-api-key") != "test-secret" || r.URL.Path != "/v1/messages" {
						t.Error("wrong Anthropic auth/path")
					}
				} else {
					if r.Header.Get("Authorization") != "Bearer test-secret" {
						t.Error("wrong OpenAI auth")
					}
					suffix := "/responses"
					if protocol == "chat-completions" {
						suffix = "/chat/completions"
					}
					if r.URL.Path != "/v1"+suffix {
						t.Error("wrong OpenAI path")
					}
				}
				requests <- body
				w.Header().Set("Content-Type", "text/event-stream")
				// Split arbitrarily across transport writes, including JSON.
				text := fixture(protocol)
				for len(text) > 0 {
					n := min(19, len(text))
					fmt.Fprint(w, text[:n])
					text = text[n:]
				}
			}))
			defer server.Close()
			model := Model{Protocol: protocol, BaseURL: server.URL + "/v1", Model: "test-model", SystemPrompt: "stable prefix", MaxOutputTokens: 4096, CacheMode: "default", key: "test-secret"}
			if protocol == "anthropic" {
				model.CacheMode = "anthropic-auto"
				model.ThinkingBudget = 1024
			}
			var visible strings.Builder
			emit := func(event Event) error {
				encoded, _ := json.Marshal(event)
				visible.Write(encoded)
				return nil
			}
			first, err := callProvider(context.Background(), server.Client(), model, nil, "first", emit)
			if err != nil {
				t.Fatal(err)
			}
			wantSummary := ""
			if protocol == "responses" {
				wantSummary = "summary only"
			}
			if first.output != "hello" || first.reasoning != wantSummary || first.usage.CacheReadTokens != 1500 || first.usage.OutputTokens != 12 {
				t.Fatal("wrong content/usage")
			}
			for _, private := range []string{"opaque-", "private thinking", "provider thinking"} {
				if strings.Contains(visible.String(), private) {
					t.Fatal("private thinking exposed in display events")
				}
			}
			history := []Turn{{Input: "first", Output: first.output, native: first.native, Status: "completed"}}
			if _, err := callProvider(context.Background(), server.Client(), model, history, "second", emit); err != nil {
				t.Fatal(err)
			}
			one, two := <-requests, <-requests
			field := "messages"
			if protocol == "responses" {
				field = "input"
			}
			var a, b []json.RawMessage
			json.Unmarshal(one[field], &a)
			json.Unmarshal(two[field], &b)
			if len(b) <= len(a) {
				t.Fatal("history not appended")
			}
			for i := range a {
				if string(a[i]) != string(b[i]) {
					t.Fatal("stable prefix rewritten")
				}
			}
			var user struct {
				Content string `json:"content"`
			}
			json.Unmarshal(b[len(b)-1], &user)
			if user.Content != "second" {
				t.Fatal("input padded/rewritten")
			}
			if protocol == "anthropic" {
				if string(one["cache_control"]) != `{"type":"ephemeral"}` {
					t.Fatal("missing native automatic caching")
				}
				var replay struct {
					Content json.RawMessage `json:"content"`
				}
				json.Unmarshal(b[1], &replay)
				if !reflect.DeepEqual(normalize(first.native), normalize(replay.Content)) {
					t.Fatal("signed blocks changed during replay")
				}
				if !strings.Contains(string(replay.Content), "opaque-signature") || !strings.Contains(string(replay.Content), "opaque-redacted") {
					t.Fatal("signature/redacted block lost")
				}
				if !strings.Contains(string(replay.Content), "provider thinking") {
					t.Fatal("private thinking lost from Anthropic replay")
				}
			} else {
				if _, exists := one["cache_control"]; exists {
					t.Fatal("Anthropic flag sent to OpenAI")
				}
				if _, exists := one["prompt_cache_options"]; exists {
					t.Fatal("model-specific cache policy forced")
				}
				if protocol == "responses" && !strings.Contains(string(two[field]), "opaque-encrypted-blob") {
					t.Fatal("encrypted reasoning lost")
				}
				if protocol == "chat-completions" && !strings.Contains(string(two[field]), `"reasoning_content":"private thinking"`) {
					t.Fatal("private reasoning lost from Chat Completions replay")
				}
			}
		})
	}
}

func normalize(raw json.RawMessage) any {
	var value any
	json.Unmarshal(raw, &value)
	return value
}

func TestProviderFailureCancellationAndRedirect(t *testing.T) {
	tests := []struct {
		name, protocol, body string
		status               int
	}{
		{"truncated-chat", "chat-completions", `data: {"choices":[{"delta":{"content":"partial"},"finish_reason":null}]}` + "\n\n", 200},
		{"truncated-responses", "responses", `data: {"type":"response.incomplete"}` + "\n\n", 200},
		{"truncated-anthropic", "anthropic", `data: {"type":"message_stop"}` + "\n\n", 200},
		{"upstream-error", "responses", "secret echo and sensitive URL", 401},
		{"tool-not-available", "chat-completions", `data: {"choices":[{"delta":{"tool_calls":[{"id":"x"}]}}]}` + "\n\n", 200},
		{"invalid-json", "anthropic", "data: [invalid]\n\n", 200},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			model := Model{Protocol: test.protocol, BaseURL: server.URL, Model: "test", MaxOutputTokens: 4096}
			_, err := callProvider(context.Background(), server.Client(), model, nil, "first", func(Event) error { return nil })
			if err == nil || strings.Contains(err.Error(), "secret echo") {
				t.Fatal("failure accepted or sensitive error leaked")
			}
		})
	}
	called := make(chan struct{}, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called <- struct{}{} }))
	defer destination.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, 307) }))
	defer redirect.Close()
	client := providerClient()
	defer client.CloseIdleConnections()
	model := Model{Protocol: "responses", BaseURL: redirect.URL, Model: "test", key: "secret"}
	if _, err := callProvider(context.Background(), client, model, nil, "hi", func(Event) error { return nil }); err == nil {
		t.Fatal("redirect accepted")
	}
	select {
	case <-called:
		t.Fatal("credential endpoint redirected")
	default:
	}
	waiting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer waiting.Close()
	model.BaseURL = waiting.URL
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := callProvider(ctx, client, model, nil, "hi", func(Event) error { return nil }); err == nil {
		t.Fatal("cancelled stream accepted")
	}
}

func TestSSELimitsAndParsing(t *testing.T) {
	var got string
	if err := readSSE(strings.NewReader(": ping\r\ndata: {\r\ndata: \"x\":1}\r\n\r\n"), func(data []byte) error { got = string(data); return nil }); err != nil || got != "{\n\"x\":1}" {
		t.Fatal("multiline CRLF not parsed", err)
	}
	if err := readSSE(strings.NewReader("data: "+strings.Repeat("x", 3*1024*1024)), func([]byte) error { return nil }); err == nil {
		t.Fatal("oversized event accepted")
	}
	if err := readSSE(strings.NewReader(strings.Repeat(": padding\n", maxResponseBytes/4)), func([]byte) error { return nil }); !errors.Is(err, ErrLimit) {
		t.Fatal("oversized full stream accepted")
	}
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		model := ModelInput{Name: "test", BaseURL: "https://example.com/v1", Model: "test", Protocol: protocol, MaxOutputTokens: 4096, CacheMode: "default"}
		if err := validateModel(&model); err != nil {
			t.Fatal(err)
		}
		model.BaseURL = "https://user:password@example.com/v1"
		if err := validateModel(&model); err == nil {
			t.Fatal("URL credential accepted")
		}
	}
}

func TestDeepSeekUsageAndExplicitTokenLimit(t *testing.T) {
	if openAIUsage(json.RawMessage(`{}`), true).Reported || anthropicUsage(json.RawMessage(`{}`)).Reported {
		t.Fatal("empty usage represented as reported statistics")
	}
	usage := openAIUsage(json.RawMessage(`{"prompt_tokens":100,"completion_tokens":8,"prompt_cache_hit_tokens":64,"prompt_cache_miss_tokens":36}`), false)
	if usage.CacheReadTokens != 64 || !usage.CacheReadReported || usage.CacheMissTokens != 36 || !usage.CacheMissReported || usage.CacheWriteReported {
		t.Fatal("cache misses were lost or misrepresented as cache writes")
	}
	_, body, err := buildRequest(Model{Protocol: "chat-completions", ChatTokenLimit: "max_tokens", MaxOutputTokens: 2048}, nil, "hello")
	if err != nil || body["max_tokens"] != 2048 {
		t.Fatal("explicit compatible token field not respected")
	}
	if _, ok := body["max_completion_tokens"]; ok {
		t.Fatal("two competing output limits sent")
	}
}

func TestResponsesReplayUsesCompleteStreamItem(t *testing.T) {
	const item = `{"type":"reasoning","id":"rs_fixture","summary":[],"encrypted_content":"done-fixture","future_field":true}`
	var collector = streamCollector{protocol: "responses", emit: func(Event) error { return nil }}
	for _, event := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_fixture"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"rs_fixture","summary":[],"encrypted_content":"aggregate-fixture"},{"type":"message","content":[]}],"usage":{}}}`,
	} {
		if err := collector.accept([]byte(event)); err != nil {
			t.Fatal(err)
		}
	}
	items, err := historyItems("responses", collector.result().native)
	if err != nil || len(items) != 2 || string(items[0]) != item {
		t.Fatal("final stream item was not retained intact")
	}
}

func TestHistoricalCheckpointIsDataBeforeTheCurrentQuestion(t *testing.T) {
	const note = "The user retained receipt Qp-47 and selected the northern region."
	const question = "Which region and which receipt?"
	history := []Turn{{Input: contextSummaryNotice, Output: note, Status: "completed"}}
	for _, protocol := range []string{"anthropic", "responses", "chat-completions"} {
		t.Run(protocol, func(t *testing.T) {
			m := Model{Protocol: protocol, SystemPrompt: "You are an operations assistant.\n\n" + historyCheckpointInstructions}
			_, body, err := buildRequest(m, history, question)
			if err != nil {
				t.Fatal(err)
			}
			field := "messages"
			if protocol == "responses" {
				field = "input"
			}
			var messages []struct {
				Role    string
				Content string
			}
			raw, err := json.Marshal(body[field])
			if err != nil || json.Unmarshal(raw, &messages) != nil {
				t.Fatal("unreadable messages")
			}
			system, _ := body["system"].(string)
			if protocol != "anthropic" {
				system = messages[0].Content
				messages = messages[1:]
			}
			if !strings.Contains(system, historyCheckpointInstructions) || strings.Contains(system, note) {
				t.Fatal("checkpoint guidance and generated data must have separate roles")
			}
			if len(messages) != 2 || messages[0].Role != "user" || messages[0].Content != contextSummaryNotice+"\n"+note ||
				messages[1].Role != "user" || messages[1].Content != question {
				t.Fatalf("unexpected checkpoint or current question: %+v", messages)
			}
			retained := Turn{ID: 2, Input: "Acknowledge only this turn.", recentTranscript: json.RawMessage(`[{"role":"user","text":"Acknowledge only this turn."},{"role":"assistant","text":"Understood."}]`)}
			_, body, err = buildRequest(m, append(history, retained), question)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = json.Marshal(body[field])
			if err != nil || json.Unmarshal(raw, &messages) != nil {
				t.Fatal("unreadable retained messages")
			}
			if protocol != "anthropic" {
				messages = messages[1:]
			}
			if len(messages) != 2 || !strings.Contains(messages[0].Content, note) ||
				strings.Count(messages[0].Content, retained.Input) != 1 || !strings.Contains(messages[0].Content, "Understood.") ||
				messages[1].Content != question {
				t.Fatal("recent turn was replayed as a current instruction or displaced the new question")
			}
		})
	}
}

func TestBackgroundSnapshotReplacesRequestOnlyData(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			model := Model{Protocol: protocol, Model: "test", MaxOutputTokens: 4096}
			history := executionFactItems(protocol, "retained native item", nil)
			options := requestOptions{items: history}
			options.background = executionFactItems(protocol, "current background", []string{"42", "43"})
			_, initial, err := buildRequest(model, nil, "new turn", options)
			if err != nil {
				t.Fatal(err)
			}
			first, _ := json.Marshal(initial)
			if strings.Count(string(first), "current background") != 1 ||
				!strings.Contains(string(first), "42") || !strings.Contains(string(first), "43") {
				t.Fatalf("missing or repeated first-request snapshot: %s", first)
			}
			options.background = executionFactItems(protocol, "current background", []string{"43"})
			_, refreshed, err := buildRequest(model, nil, "new turn", options)
			if err != nil {
				t.Fatal(err)
			}
			second, _ := json.Marshal(refreshed)
			if strings.Count(string(second), "current background") != 1 ||
				strings.Contains(string(second), "42") || !strings.Contains(string(second), "43") ||
				len(options.items) != 1 || !strings.Contains(string(options.items[0]), "retained native item") {
				t.Fatalf("prior snapshot accumulated or entered native history: %s", second)
			}
		})
	}
}
