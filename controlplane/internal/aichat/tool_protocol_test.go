package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func toolFixture(protocol string) string {
	switch protocol {
	case "responses":
		return `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","encrypted_content":"opaque-tool-state","summary":[]},{"type":"function_call","id":"fc1","call_id":"call1","name":"list_assets","arguments":"{}","status":"completed"}],"usage":{"input_tokens":100,"output_tokens":10}}}` + "\n\n"
	case "chat-completions":
		return `data: {"choices":[{"delta":{"reasoning_content":"visible thinking","tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"list_assets","arguments":"{"}}]},"finish_reason":null}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":100,"completion_tokens":10}}

data: [DONE]

`
	case "anthropic":
		return `data: {"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":0}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"visible thinking","signature":"opaque-tool-state"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call1","name":"list_assets","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"}"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":10}}

data: {"type":"message_stop"}

`
	}
	return ""
}

func TestThreeProtocolToolContinuation(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			requests := make(chan map[string]json.RawMessage, 3)
			round := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&input) != nil {
					t.Error("invalid request")
				}
				requests <- input
				w.Header().Set("Content-Type", "text/event-stream")
				round++
				if round == 1 {
					fmt.Fprint(w, toolFixture(protocol))
				} else {
					fmt.Fprint(w, fixture(protocol))
				}
			}))
			defer server.Close()
			model := Model{Protocol: protocol, BaseURL: server.URL, Model: "test", SystemPrompt: ToolPrompt, MaxOutputTokens: 4096}
			options := requestOptions{definitions: aitools.Definitions()}
			emit := func(Event) error { return nil }
			first, err := callProvider(context.Background(), server.Client(), model, nil, "inspect", emit, options)
			if err != nil {
				t.Fatal(err)
			}
			if len(first.calls) != 1 || first.calls[0].ID != "call1" || first.calls[0].Name != "list_assets" || string(first.calls[0].Arguments) != "{}" {
				t.Fatal("incomplete tool arguments or identity")
			}
			items, err := resultItems(protocol, first)
			if err != nil {
				t.Fatal(err)
			}
			options.items = append(options.items, items...)
			outcome := aitools.Outcome{Data: json.RawMessage(`{"items":[],"next_offset":null}`)}
			options.items = append(options.items, toolResultItems(protocol, first.calls, []aitools.Outcome{outcome})...)
			second, err := callProvider(context.Background(), server.Client(), model, nil, "inspect", emit, options)
			if err != nil || second.output != "hello" || len(second.calls) != 0 {
				t.Fatal("tool return continuation failed", err)
			}
			one, two := <-requests, <-requests
			if string(one["tools"]) != string(two["tools"]) {
				t.Fatal("tool definitions changed mid-turn")
			}
			field := "messages"
			if protocol == "responses" {
				field = "input"
			}
			if !strings.Contains(string(two[field]), "call1") || !strings.Contains(string(two[field]), "next_offset") {
				t.Fatal("tool result association lost")
			}
			if protocol != "chat-completions" && !strings.Contains(string(two[field]), "opaque-tool-state") {
				t.Fatal("signed/encrypted reasoning discarded")
			}
			if protocol == "chat-completions" && !strings.Contains(string(two[field]), "reasoning_content") {
				t.Fatal("DeepSeek thinking discarded on tool return")
			}
			finalItems, _ := resultItems(protocol, second)
			all := append(options.items, finalItems...)
			native, _ := json.Marshal(nativeHistory{Version: 1, Items: all})
			history := []Turn{{Input: "inspect", Status: "completed", native: native}}
			_, body, err := buildRequest(model, history, "continue", requestOptions{definitions: aitools.Definitions()})
			if err != nil {
				t.Fatal(err)
			}
			var decoded []json.RawMessage
			raw, _ := json.Marshal(body[field])
			json.Unmarshal(raw, &decoded)
			replay := decoded[2 : len(decoded)-1]
			if protocol == "anthropic" {
				replay = decoded[1 : len(decoded)-1]
			}
			if !reflect.DeepEqual(normalize(mustJSON(all)), normalize(mustJSON(replay))) {
				t.Fatal("persisted native tool history changed")
			}
		})
	}
}

func TestVisibleToolOpeningSurvivesNativeContinuation(t *testing.T) {
	const opening = "我先查看已授权的资产，确认哪些服务器在线。"
	fixtures := map[string]string{
		"responses": `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + opening + `"}]},{"type":"function_call","call_id":"call1","name":"list_assets","arguments":"{}","status":"completed"}]}}

`,
		"chat-completions": `data: {"choices":[{"delta":{"content":"` + opening + `"},"finish_reason":null}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"list_assets","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`,
		"anthropic": `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"` + opening + `"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call1","name":"list_assets","input":{}}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}

data: {"type":"message_stop"}

`,
	}
	for protocol, stream := range fixtures {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, stream)
			}))
			defer server.Close()
			model := Model{Protocol: protocol, BaseURL: server.URL, Model: "test", MaxOutputTokens: 4096}
			options := requestOptions{definitions: aitools.Definitions()}
			var displayed strings.Builder
			result, err := callProvider(context.Background(), server.Client(), model, nil, "查看资产", func(event Event) error {
				if event.Type == "text" {
					displayed.WriteString(event.Text)
				}
				return nil
			}, options)
			if err != nil || len(result.calls) != 1 || displayed.String() != opening || result.output != opening {
				t.Fatalf("opening was not displayed before the tool batch became available: displayed=%q output=%q calls=%d err=%v", displayed.String(), result.output, len(result.calls), err)
			}
			items, err := resultItems(protocol, result)
			if err != nil {
				t.Fatal(err)
			}
			options.items = append(items, toolResultItems(protocol, result.calls, []aitools.Outcome{{Data: json.RawMessage(`{"items":[]}`)}})...)
			_, body, err := buildRequest(model, nil, "查看资产", options)
			if err != nil {
				t.Fatal(err)
			}
			field := "messages"
			if protocol == "responses" {
				field = "input"
			}
			history := string(mustJSON(body[field]))
			if start, tool := strings.Index(history, opening), strings.Index(history, "call1"); start < 0 || tool <= start {
				t.Fatal("opening was lost or moved after the tool in native continuation")
			}
		})
	}
}

func mustJSON(value any) json.RawMessage { raw, _ := json.Marshal(value); return raw }

func TestInvalidToolCallsFailBeforeDispatch(t *testing.T) {
	for _, calls := range [][]aitools.Call{
		{{ID: "", Name: "list_assets", Arguments: json.RawMessage(`{}`)}},
		{{ID: "same", Name: "a", Arguments: json.RawMessage(`{}`)}, {ID: "same", Name: "b", Arguments: json.RawMessage(`{}`)}},
		{{ID: "a", Name: "list_assets", Arguments: json.RawMessage(`{"offset":`)}},
	} {
		if validateCalls(calls) == nil {
			t.Fatal("invalid tool call accepted")
		}
	}
	var args struct {
		HostID string `json:"host_id"`
	}
	for _, raw := range []string{`{"host_id":"1","actor":"admin"}`, `null`, `{"host_id":"1"} {}`, `{"host_id":"1","sql":"DELETE FROM users"}`} {
		if aitools.Decode(json.RawMessage(raw), &args) == nil {
			t.Fatal("undeclared argument accepted")
		}
	}
}

func TestToolsWithoutThinkingOrAnswerText(t *testing.T) {
	samples := map[string]string{
		"responses":        `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"call1","name":"list_assets","arguments":"{}"}]}}` + "\n\n",
		"chat-completions": `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"list_assets","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n",
		"anthropic":        `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call1","name":"list_assets","input":{}}}` + "\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	for protocol, sample := range samples {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, sample)
			}))
			defer server.Close()
			model := Model{Protocol: protocol, BaseURL: server.URL}
			options := requestOptions{definitions: aitools.Definitions()}
			for step := 0; step < 2; step++ {
				// Even the next provider response can consist entirely of
				// another tool call, without any thinking or assistant text.
				result, err := callProvider(context.Background(), server.Client(), model, nil, "inspect", func(Event) error { return nil }, options)
				if err != nil || len(result.calls) != 1 || result.output != "" || result.reasoning != "" {
					t.Fatal("tool-only response rejected", err)
				}
				items, _ := resultItems(protocol, result)
				options.items = append(options.items, items...)
				options.items = append(options.items, toolResultItems(protocol, result.calls, []aitools.Outcome{{Data: json.RawMessage(`{"items":[]}`)}})...)
			}
		})
	}
}
