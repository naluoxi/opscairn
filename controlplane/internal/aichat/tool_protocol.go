package aichat

import (
	"encoding/json"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

const maxToolCallsPerResponse = 32

type toolCallLimitError struct {
	scope string
	limit int
}

func (e *toolCallLimitError) Error() string {
	return fmt.Sprintf("%s最多允许 %d 次工具调用，请拆分任务后继续", e.scope, e.limit)
}

func (e *toolCallLimitError) Unwrap() error { return ErrLimit }

type requestOptions struct {
	meter          contextMeter
	overflow       bool
	hasResponse    bool
	promptCacheKey string
	trace          *Run
	kind           string
	personalMemory string
	executionMode  operation.Mode
	visibleSummary bool
	resuming       bool
	compactionBase int // Fixed input after starting or compacting this turn.
	images         []Image
	references     []WorkspaceReference
	definitions    []aitools.Definition
	items          []json.RawMessage
	lastBackground string
	lastBatch      *completedToolBatch
	replyEnd       int // End of a no-tool reply, before newly adopted steering.
}

// Property of the current run only. Native assistant items (including signed
// thinking) and their matching results must be retained or omitted as a batch.
type completedToolBatch struct {
	assistant []json.RawMessage
	calls     []aitools.Call
	outcomes  []aitools.Outcome
	end       int
}

type nativeHistory struct {
	ReplayCost int               `json:"replay_cost,omitempty"`
	Resumed    bool              `json:"resumed,omitempty"`
	Version    int               `json:"version"`
	Items      []json.RawMessage `json:"items"`
}

func historyItems(protocol string, raw json.RawMessage) ([]json.RawMessage, error) {
	var envelope nativeHistory
	if len(raw) > 0 && raw[0] == '{' && json.Unmarshal(raw, &envelope) == nil && envelope.Version == 1 {
		if len(envelope.Items) == 0 {
			return nil, ErrIncomplete
		}
		return envelope.Items, nil
	}
	switch protocol {
	case "responses":
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return nil, ErrIncomplete
		}
		return items, nil
	case "chat-completions":
		return []json.RawMessage{raw}, nil
	case "anthropic":
		message, _ := json.Marshal(map[string]any{"role": "assistant", "content": raw})
		return []json.RawMessage{message}, nil
	}
	return nil, ErrIncomplete
}

func appendProviderItems(protocol string, body map[string]any, options requestOptions) {
	field := "messages"
	if protocol == "responses" {
		field = "input"
	}
	existing, _ := json.Marshal(body[field])
	var items []json.RawMessage
	json.Unmarshal(existing, &items)
	items = providerItems(protocol, items, options.items)
	body[field] = items
	if len(options.definitions) == 0 {
		return
	}
	tools := []any{}
	for _, definition := range options.definitions {
		switch protocol {
		case "responses":
			tools = append(tools, map[string]any{"type": "function", "name": definition.Name, "description": definition.Description, "parameters": definition.Parameters, "strict": false})
		case "chat-completions":
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": definition.Name, "description": definition.Description, "parameters": definition.Parameters}})
		case "anthropic":
			tools = append(tools, map[string]any{"name": definition.Name, "description": definition.Description, "input_schema": definition.Parameters})
		}
	}
	body["tools"] = tools
}

func resultItems(protocol string, result providerResult) ([]json.RawMessage, error) {
	switch protocol {
	case "responses":
		var items []json.RawMessage
		if json.Unmarshal(result.native, &items) != nil {
			return nil, ErrIncomplete
		}
		return items, nil
	case "chat-completions":
		return []json.RawMessage{result.native}, nil
	case "anthropic":
		message, _ := json.Marshal(map[string]any{"role": "assistant", "content": result.native})
		return []json.RawMessage{message}, nil
	}
	return nil, ErrIncomplete
}

func toolResultItems(protocol string, calls []aitools.Call, outcomes []aitools.Outcome) []json.RawMessage {
	items := []json.RawMessage{}
	blocks := []any{}
	for i, call := range calls {
		outcome := outcomes[i]
		var item any
		switch protocol {
		case "responses":
			item = map[string]any{"type": "function_call_output", "call_id": call.ID, "output": string(outcome.Data)}
		case "chat-completions":
			item = map[string]any{"role": "tool", "tool_call_id": call.ID, "content": string(outcome.Data)}
		case "anthropic":
			blocks = append(blocks, map[string]any{"type": "tool_result", "tool_use_id": call.ID, "content": string(outcome.Data), "is_error": outcome.Failed})
		}
		if item != nil {
			raw, _ := json.Marshal(item)
			items = append(items, raw)
		}
	}
	if protocol == "anthropic" {
		raw, _ := json.Marshal(map[string]any{"role": "user", "content": blocks})
		items = append(items, raw)
	}
	return items
}

func validateCalls(calls []aitools.Call) error {
	if len(calls) > maxToolCallsPerResponse {
		return &toolCallLimitError{scope: "单次模型响应", limit: maxToolCallsPerResponse}
	}
	seen := map[string]bool{}
	for _, call := range calls {
		if call.ID == "" || len(call.ID) > 200 || call.Name == "" || len(call.Name) > 128 || len(call.Arguments) > 16*1024 || !json.Valid(call.Arguments) || seen[call.ID] {
			return fmt.Errorf("%w：工具调用标识或参数不完整", ErrIncomplete)
		}
		seen[call.ID] = true
	}
	return nil
}
