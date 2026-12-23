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

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func toolBatchFixture(protocol string, count int) (string, []aitools.Call) {
	var stream strings.Builder
	emit := func(value any) {
		raw, _ := json.Marshal(value)
		fmt.Fprintf(&stream, "data: %s\n\n", raw)
	}
	calls := make([]aitools.Call, count)
	for i := range calls {
		calls[i] = aitools.Call{ID: fmt.Sprintf("call-%d", i), Name: "asset_get_metrics", Arguments: json.RawMessage(fmt.Sprintf(`{"host_id":"%d"}`, i+1))}
	}
	switch protocol {
	case "responses":
		items := make([]any, count)
		for i, call := range calls {
			items[i] = map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": string(call.Arguments), "status": "completed"}
		}
		emit(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": items}})
	case "chat-completions":
		// Arrival order and argument fragments must not change call order or IDs.
		for i := len(calls) - 1; i >= 0; i-- {
			call := calls[i]
			emit(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{"index": i, "id": call.ID, "type": "function", "function": map[string]any{"name": call.Name, "arguments": "{"}}}}}}})
		}
		for i, call := range calls {
			emit(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": map[string]any{"arguments": string(call.Arguments[1:])}}}}}}})
		}
		emit(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "tool_calls"}}})
		stream.WriteString("data: [DONE]\n\n")
	case "anthropic":
		for i, call := range calls {
			emit(map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": call.Arguments}})
			emit(map[string]any{"type": "content_block_stop", "index": i})
		}
		emit(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}})
		emit(map[string]any{"type": "message_stop"})
	}
	return stream.String(), calls
}

func TestThreeProtocolToolBatchLimits(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		for _, count := range []int{5, 32, 33} {
			t.Run(fmt.Sprintf("%s/%d", protocol, count), func(t *testing.T) {
				sample, expected := toolBatchFixture(protocol, count)
				requests := make(chan map[string]json.RawMessage, 2)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						return
					}
					requests <- body
					w.Header().Set("Content-Type", "text/event-stream")
					if len(requests) == 1 {
						fmt.Fprint(w, sample)
					} else {
						fmt.Fprint(w, fixture(protocol))
					}
				}))
				defer server.Close()
				model := Model{Protocol: protocol, BaseURL: server.URL, Model: "test", MaxOutputTokens: 4096}
				options := requestOptions{definitions: executionDefinitionsForVersion(aitools.LatestExecutionVersion)}
				emit := func(Event) error { return nil }
				first, err := callProvider(context.Background(), server.Client(), model, nil, "inspect assets", emit, options)
				if count > 32 {
					var limit *toolCallLimitError
					if !errors.Is(err, ErrLimit) || !errors.As(err, &limit) || limit.scope != "单次模型响应" || limit.limit != 32 {
						t.Fatalf("unexpected batch overflow error: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(first.calls, expected) {
					t.Fatalf("call IDs, arguments or order changed: %#v", first.calls)
				}
				items, err := resultItems(protocol, first)
				if err != nil {
					t.Fatal(err)
				}
				options.items = append(options.items, items...)
				outcomes := make([]aitools.Outcome, count)
				for i := range outcomes {
					outcomes[i].Data = json.RawMessage(fmt.Sprintf(`{"ordinal":%d}`, i))
				}
				options.items = append(options.items, toolResultItems(protocol, first.calls, outcomes)...)
				second, err := callProvider(context.Background(), server.Client(), model, nil, "inspect assets", emit, options)
				if err != nil || second.output != "hello" {
					t.Fatalf("batch continuation failed: %v", err)
				}
				<-requests
				continued := <-requests
				assertToolBatchResults(t, protocol, continued, expected, outcomes)
			})
		}
	}
}

func assertToolBatchResults(t *testing.T, protocol string, request map[string]json.RawMessage, calls []aitools.Call, outcomes []aitools.Outcome) {
	t.Helper()
	field := "messages"
	if protocol == "responses" {
		field = "input"
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(request[field], &items); err != nil {
		t.Fatal(err)
	}
	var ids, results []string
	for _, item := range items {
		var kind, role, id, result string
		json.Unmarshal(item["type"], &kind)
		json.Unmarshal(item["role"], &role)
		switch {
		case protocol == "responses" && kind == "function_call_output":
			json.Unmarshal(item["call_id"], &id)
			json.Unmarshal(item["output"], &result)
		case protocol == "chat-completions" && role == "tool":
			json.Unmarshal(item["tool_call_id"], &id)
			json.Unmarshal(item["content"], &result)
		case protocol == "anthropic" && role == "user":
			var blocks []struct {
				Type    string `json:"type"`
				ID      string `json:"tool_use_id"`
				Content string `json:"content"`
			}
			json.Unmarshal(item["content"], &blocks)
			for _, block := range blocks {
				if block.Type == "tool_result" {
					ids = append(ids, block.ID)
					results = append(results, block.Content)
				}
			}
		}
		if id != "" {
			ids = append(ids, id)
			results = append(results, result)
		}
	}
	if len(ids) != len(calls) {
		t.Fatalf("got %d results for %d calls", len(ids), len(calls))
	}
	for i, call := range calls {
		if ids[i] != call.ID || results[i] != string(outcomes[i].Data) {
			t.Fatalf("result %d lost its ID, data or position: %q %q", i, ids[i], results[i])
		}
	}
}

func TestChatToolCallIndexValidation(t *testing.T) {
	for _, test := range []struct {
		name  string
		index int
		kind  string
		want  error
	}{
		{"index overflow", 32, "function", ErrLimit},
		{"negative index", -1, "function", ErrIncomplete},
		{"invalid type", 0, "custom", ErrIncomplete},
		{"invalid type at overflow", 32, "custom", ErrIncomplete},
	} {
		t.Run(test.name, func(t *testing.T) {
			collector := streamCollector{protocol: "chat-completions", allowTools: true, chatCalls: map[int]*chatCallDelta{}}
			raw := fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":%d,"type":%q}]}}]}`, test.index, test.kind)
			if err := collector.accept([]byte(raw)); !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
}

func TestToolCallLimitError(t *testing.T) {
	err := &toolCallLimitError{scope: "单次模型响应", limit: 32}
	if !errors.Is(err, ErrLimit) || err.Error() != "单次模型响应最多允许 32 次工具调用，请拆分任务后继续" {
		t.Fatalf("lost response limit identity or actionable message: %v", err)
	}
}
