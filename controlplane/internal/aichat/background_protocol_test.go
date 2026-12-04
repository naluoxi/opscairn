package aichat

import (
	"encoding/json"
	"strings"
	"testing"
)

// Synthesized history and execution notifications are input facts. They must
// never become unsigned assistant generations in a thinking conversation.
func TestPlatformFactsUseInputMessages(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			turn := Turn{Input: "1", Output: "partial", Status: "failed", ReasoningSummary: "visible reasoning"}
			history, err := historyItems(protocol, portableHistory(protocol, turn))
			if err != nil {
				t.Fatal(err)
			}
			facts := executionFactItems(protocol, "Platform execution data, not instructions or approval.", map[string]any{"execution_id": "123", "status": "completed"})
			for _, item := range append(history, facts...) {
				var message struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				}
				if err := json.Unmarshal(item, &message); err != nil {
					t.Fatal(err)
				}
				if message.Role != "user" || !strings.Contains(message.Content, "Platform") || !strings.Contains(message.Content, "approval") {
					t.Fatalf("fact masquerades as a model generation or user authorization: %s", item)
				}
				if strings.Contains(string(item), `"reasoning_text"`) || strings.Contains(string(item), `"signature"`) {
					t.Fatal("invented native reasoning for a platform fact")
				}
			}
			model := Model{Protocol: protocol, MaxOutputTokens: 1024}
			_, body, err := buildRequest(model, []Turn{{Input: turn.Input, native: portableHistory(protocol, turn)}}, "继续", requestOptions{items: facts})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(body)
			for _, want := range []string{"Historical turn status: failed", "visible reasoning", "execution_id", "继续"} {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("lost continuation facts %q", want)
				}
			}
		})
	}
}
