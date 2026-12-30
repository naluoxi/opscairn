package aichat

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Keep a contiguous suffix of complete terminal turns. Leave half of the
// remaining space for the continuation and its next batch of tool results.
func (r *Run) checkpointHistory(summary Turn, options requestOptions, threshold int) []Turn {
	history := []Turn{summary}
	fixed := estimateContext(r.model, history, historyInput(r.turn), options)
	remaining := (threshold - fixed) / 2
	var recent []Turn
	for i := len(r.history) - 1; i >= 0 && remaining > 0; i-- {
		turn := r.history[i]
		if turn.ID == 0 {
			break
		}
		if turn.ID > r.summaryThrough {
			turn = recentHistoryTurn(turn)
		}
		cost := (utf8.RuneCount(turn.recentTranscript)+1)/2 + len(turn.Images)*8192 + 8
		if cost > remaining {
			break
		}
		remaining -= cost
		recent = append(recent, turn)
	}
	slices.Reverse(recent)
	return append(history, recent...)
}

// These are quoted original roles inside one historical record. They are not
// provider messages and cannot act as a fresh instruction or a live tool call.
type transcriptEntry struct {
	References []WorkspaceReference `json:"references,omitempty"`

	Role       string              `json:"original_role"`
	Text       string              `json:"text,omitempty"`
	Source     string              `json:"source,omitempty"`
	Name       string              `json:"name,omitempty"`
	CallID     string              `json:"call_id,omitempty"`
	CallStatus string              `json:"call_status,omitempty"`
	RecordedAt string              `json:"recorded_at,omitempty"`
	Target     map[string]idgen.ID `json:"target,omitempty"`
	Result     json.RawMessage     `json:"result,omitempty"`
}

func transcriptToolEntry(tool ToolView, shortenOutput bool) transcriptEntry {
	entry := transcriptEntry{
		Role: "tool", Name: tool.Name, CallID: tool.CallID, CallStatus: tool.Status,
		RecordedAt: tool.CreatedAt.Format(time.RFC3339), Target: compactToolTargets(tool.Arguments),
		Result: tool.Result,
	}
	if shortenOutput {
		entry.Result = recentToolResult(tool.Result)
	}
	if len(entry.Result) == 0 {
		entry.Text = "No confirmed result was recorded. Effects are unknown; do not retry the original operation."
	}
	return entry
}

func recentHistoryTurn(turn Turn) Turn {
	turn.recentTranscript = turnTranscript(turn, true)
	turn.native = nil
	return turn
}

// The summarizer reads full recorded results. The recent transcript shares the
// same speakers and chronology but bounds long tool output for every replay.
func turnTranscript(turn Turn, shortenOutput bool) json.RawMessage {
	role := "user"
	if turn.Source == "execution" {
		role = "platform"
	}
	entries := []transcriptEntry{{Role: role, Text: turn.Input + turn.libraryText, References: turn.References}}
	tools := make(map[idgen.ID]ToolView, len(turn.Tools))
	for _, tool := range turn.Tools {
		tools[tool.ID] = tool
	}
	steering := make(map[idgen.ID]transcriptEntry)
	for _, message := range turn.UserMessages {
		if message.Mode == "steer" && message.Status == "included" {
			steering[message.ID] = transcriptEntry{Role: "user", Source: "steering", Text: message.Content, References: message.References}
		}
	}
	hasText := false
	for _, part := range turn.Segments {
		switch part.Type {
		case "text":
			entries = append(entries, transcriptEntry{Role: "assistant", Text: part.Text})
			hasText = true
		case "tool":
			if tool, ok := tools[part.ToolID]; ok {
				entries = append(entries, transcriptToolEntry(tool, shortenOutput))
				delete(tools, part.ToolID)
			}
		case "user_message":
			if message, ok := steering[part.MessageID]; ok {
				entries = append(entries, message)
				delete(steering, part.MessageID)
			}
		}
	}
	// Older turns or interrupted progress writes can lack timeline segments.
	// Recover the independently persisted facts in their stored order.
	for _, tool := range turn.Tools {
		if _, ok := tools[tool.ID]; ok {
			entries = append(entries, transcriptToolEntry(tool, shortenOutput))
		}
	}
	if !hasText && turn.Output != "" {
		entries = append(entries, transcriptEntry{Role: "assistant", Text: turn.Output})
	}
	for _, message := range turn.UserMessages {
		if entry, ok := steering[message.ID]; ok {
			entries = append(entries, entry)
		}
	}
	record := struct {
		TurnID             idgen.ID          `json:"turn_id"`
		Source             string            `json:"source"`
		TriggerExecutionID idgen.ID          `json:"trigger_execution_id,omitempty"`
		Status             string            `json:"status"`
		Error              string            `json:"error,omitempty"`
		Messages           []transcriptEntry `json:"messages"`
	}{turn.ID, turn.Source, turn.TriggerExecutionID, turn.Status, turn.Error, entries}
	raw, _ := json.Marshal(record)
	return raw
}

// A clipped excerpt can miss an execution identifier or the receipt's actual
// outcome. Carry bounded status fields separately from the excerpt.
func recentToolResult(raw json.RawMessage) json.RawMessage {
	const limit = 2048
	if len(raw) <= limit {
		if len(raw) == 0 || json.Valid(raw) {
			return raw
		}
		// Preserve a legacy text receipt without invalidating the whole turn's JSON.
		text, _ := json.Marshal(string(raw))
		return text
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	projected := recentResultFacts(fields)
	for _, key := range []string{"session", "result", "error"} {
		var nested map[string]json.RawMessage
		if json.Unmarshal(fields[key], &nested) == nil {
			if facts := recentResultFacts(nested); len(facts) > 0 {
				projected[key], _ = json.Marshal(facts)
			}
		}
	}
	const edge = 512
	head := strings.ToValidUTF8(string(raw[:edge]), "")
	tail := strings.ToValidUTF8(string(raw[len(raw)-edge:]), "")
	projected["context_compacted"] = json.RawMessage("true")
	projected["output_excerpt"], _ = json.Marshal(head + "\n[… omitted …]\n" + tail)
	result, _ := json.Marshal(projected)
	return result
}

func recentResultFacts(fields map[string]json.RawMessage) map[string]json.RawMessage {
	result := make(map[string]json.RawMessage)
	for _, key := range []string{
		"id", "execution_id", "session_id", "host_id", "database_id", "connection_id", "memory_id",
		"status", "code", "reason_code", "outcome_known", "running", "started", "denied",
		"exit_code", "state_preserved", "truncated", "transaction_state",
	} {
		value := fields[key]
		if len(value) > 0 && len(value) <= 128 && value[0] != '{' && value[0] != '[' {
			result[key] = value
		}
	}
	return result
}
