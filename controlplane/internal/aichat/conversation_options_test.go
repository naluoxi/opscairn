package aichat

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestConversationCapabilityParameters(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			model := Model{Protocol: protocol, MaxOutputTokens: 393216, EffortFormat: "numeric", Reasoning: "37"}
			if protocol == "anthropic" {
				model.Reasoning = "high"
				model.EffortFormat = "named"
			}
			if err := validateSession(model); err != nil {
				t.Fatal(err)
			}
			img := Image{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("fixture bytes"))}
			_, body, err := buildRequest(model, nil, "look", requestOptions{images: []Image{img}})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(body)
			if !strings.Contains(string(raw), "393216") || !strings.Contains(string(raw), img.Data) {
				t.Fatal("image or output configuration lost")
			}
			if protocol == "responses" && !strings.Contains(string(raw), `"effort":37`) {
				t.Fatal("numeric effort converted to string")
			}
			if protocol == "chat-completions" && !strings.Contains(string(raw), `"reasoning_effort":37`) {
				t.Fatal("numeric effort converted to string")
			}
			if protocol == "anthropic" && !strings.Contains(string(raw), `"output_config":{"effort":"high"}`) {
				t.Fatal("adaptive effort lost")
			}
		})
	}
	model := Model{Protocol: "responses", Reasoning: "37", EffortFormat: "named"}
	if validateSession(model) == nil {
		t.Fatal("numeric value allowed without capability")
	}
	if err := validateImages([]Image{{MediaType: "image/png", Data: "invalid"}}, true); err == nil {
		t.Fatal("malformed base64 allowed")
	}
	if err := validateImages([]Image{{MediaType: "image/svg+xml", Data: base64.StdEncoding.EncodeToString([]byte("<svg/>"))}}, true); err == nil {
		t.Fatal("active format allowed")
	}
	if outputByteLimit(Model{MaxOutputTokens: 393216}) <= outputByteLimit(Model{MaxOutputTokens: 4096}) {
		t.Fatal("transport budget did not scale")
	}
}

func TestPortableHistoryAndSummaryExcludeOpaqueState(t *testing.T) {
	turn := Turn{
		Output: "answer", ReasoningSummary: "visible reasoning",
		native: json.RawMessage(`{"encrypted_content":"opaque-state"}`),
		Tools:  []ToolView{{Name: "database_query_sql", Result: json.RawMessage(`{"password":"fixture-value"}`)}},
	}
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		for _, raw := range []json.RawMessage{portableHistory(protocol, turn), summaryHistoryItems(Model{Protocol: protocol}, turn)} {
			if strings.Contains(string(raw), "opaque-state") || !strings.Contains(string(raw), "fixture-value") {
				t.Fatal("model switch or summary lost business data or exposed opaque state")
			}
		}
		if !strings.Contains(string(portableHistory(protocol, turn)), "visible reasoning") {
			t.Fatal("portable history lost visible reasoning")
		}
	}
	raw := json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"signed-secret","signature":"signature-value"},{"type":"redacted_thinking","data":"opaque-state"},{"type":"text","text":"visible"}]}`)
	safe := visibleItem(raw)
	if strings.Contains(safe, "signed-secret") || strings.Contains(safe, "signature-value") || strings.Contains(safe, "opaque-state") || !strings.Contains(safe, "visible") {
		t.Fatal("native blocks reached summary")
	}
	call := visibleItem(json.RawMessage(`{"role":"assistant","content":[{"type":"tool_use","name":"asset_get_metrics","id":"call-1","input":{"unused":"raw-argument"}}]}`))
	result := visibleItem(json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1","content":"observed-value"}]}`))
	if !strings.Contains(call, "asset_get_metrics") || !strings.Contains(call, "call-1") || strings.Contains(call, "raw-argument") ||
		!strings.Contains(result, "call-1") || !strings.Contains(result, "observed-value") {
		t.Fatal("summary lost the tool call/result pair or forwarded raw arguments")
	}
}
