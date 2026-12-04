package aichat

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestDeclaredReasoningAdmission(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			capabilities := &ReasoningCapabilities{NamedEfforts: []string{"low", "max"}}
			model := Model{Protocol: protocol, EffortFormat: "named", MaxOutputTokens: 16384, ReasoningCapabilities: capabilities}
			for _, effort := range []string{"", "low", "max"} {
				model.Reasoning = effort
				if err := validateSession(model); err != nil {
					t.Fatalf("allowed setting %q: %v", effort, err)
				}
			}
			for _, effort := range []string{"medium", "high", "ultra", "none", "adaptive", "75", "unknown"} {
				model.Reasoning = effort
				if err := validateSession(model); !errors.Is(err, ErrInvalid) {
					t.Fatalf("undeclared setting %q accepted: %v", effort, err)
				}
			}
			capabilities.SupportsNone = true
			model.Reasoning = "none"
			if err := validateSession(model); err != nil {
				t.Fatal(err)
			}
			model.Reasoning, model.ThinkingBudget = "", 1024
			if err := validateSession(model); !errors.Is(err, ErrInvalid) {
				t.Fatal("undeclared budget accepted", err)
			}
		})
	}
	model := Model{Protocol: "responses", EffortFormat: "numeric", MaxOutputTokens: 4096,
		ReasoningCapabilities: &ReasoningCapabilities{NumericRange: &ReasoningRange{Min: 25, Max: 75}}}
	for _, effort := range []string{"25", "37", "75"} {
		model.Reasoning = effort
		if err := validateSession(model); err != nil {
			t.Fatal(err)
		}
		if reflect.TypeOf(reasoningValue(model)).Kind() != reflect.Int {
			t.Fatal("declared numeric effort was converted to a label or string")
		}
	}
	for _, effort := range []string{"24", "76", "37.5", "high", "0"} {
		model.Reasoning = effort
		if err := validateSession(model); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid numeric setting accepted", effort, err)
		}
	}
	model = Model{Protocol: "anthropic", EffortFormat: "named", MaxOutputTokens: 16384,
		ReasoningCapabilities: &ReasoningCapabilities{SupportsAdaptive: true, SupportsNone: true, BudgetRange: &ReasoningRange{Min: 2048, Max: 8192}}}
	model.Reasoning = "adaptive"
	if err := validateSession(model); err != nil {
		t.Fatal(err)
	}
	for _, budget := range []int{2048, 8192} {
		model.Reasoning, model.ThinkingBudget = "", budget
		if err := validateSession(model); err != nil {
			t.Fatal(err)
		}
	}
	for _, budget := range []int{-1, 1024, 8193} {
		model.ThinkingBudget = budget
		if err := validateSession(model); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid budget accepted", budget, err)
		}
	}
	for _, effort := range []string{"none", "adaptive", "low"} {
		model.Reasoning, model.ThinkingBudget = effort, 2048
		if err := validateSession(model); !errors.Is(err, ErrInvalid) {
			t.Fatal("two reasoning modes accepted", effort, err)
		}
	}
}

func TestReasoningDeclarationShapeAndProtocol(t *testing.T) {
	for _, raw := range []string{`[]`, `true`, `{"named_efforts":"high"}`, `{"supports_adaptiv":true}`, `{"numeric_range":{"min":1.5,"max":100}}`, `{} {}`} {
		if _, err := decodeReasoningCapabilities(json.RawMessage(raw)); !errors.Is(err, ErrInvalid) {
			t.Fatal("malformed declaration accepted", raw, err)
		}
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage("null"), json.RawMessage(" null ")} {
		capabilities, err := decodeReasoningCapabilities(raw)
		if err != nil || capabilities != nil {
			t.Fatal("legacy declaration changed", err)
		}
	}
	empty, err := decodeReasoningCapabilities(json.RawMessage("{}"))
	if err != nil || empty == nil || empty.NamedEfforts == nil {
		t.Fatal("explicit default-only declaration must remain distinct from null", err)
	}
	cases := []struct {
		protocol     string
		format       string
		capabilities ReasoningCapabilities
	}{
		{"responses", "named", ReasoningCapabilities{NamedEfforts: []string{"low", "low"}}},
		{"responses", "named", ReasoningCapabilities{NamedEfforts: []string{"none"}}},
		{"anthropic", "named", ReasoningCapabilities{NamedEfforts: []string{"ultra"}}},
		{"responses", "named", ReasoningCapabilities{SupportsAdaptive: true}},
		{"responses", "named", ReasoningCapabilities{BudgetRange: &ReasoningRange{Min: 1024, Max: 2048}}},
		{"responses", "named", ReasoningCapabilities{NumericRange: &ReasoningRange{Min: 1, Max: 100}}},
		{"responses", "numeric", ReasoningCapabilities{NumericRange: &ReasoningRange{Min: 0, Max: 100}}},
		{"responses", "numeric", ReasoningCapabilities{NumericRange: &ReasoningRange{Min: 1, Max: 101}}},
		{"responses", "numeric", ReasoningCapabilities{NumericRange: &ReasoningRange{Min: 60, Max: 40}}},
		{"anthropic", "named", ReasoningCapabilities{BudgetRange: &ReasoningRange{Min: 512, Max: 2048}}},
		{"anthropic", "named", ReasoningCapabilities{BudgetRange: &ReasoningRange{Min: 1024, Max: 4096}}},
	}
	for _, test := range cases {
		if err := validateReasoningCapabilities(test.protocol, test.format, 4096, &test.capabilities); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid declaration accepted: %+v (%v)", test, err)
		}
	}
	var omitted, reset ModelInput
	if err := json.Unmarshal([]byte(`{"name":"rename"}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"reasoning_capabilities":null}`), &reset); err != nil {
		t.Fatal(err)
	}
	if len(omitted.ReasoningCapabilities) != 0 || string(reset.ReasoningCapabilities) != "null" {
		t.Fatal("omission and explicit compatibility reset were collapsed")
	}
}

func TestReasoningWireSemanticsRemainDistinct(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		model := Model{Protocol: protocol, MaxOutputTokens: 16384, EffortFormat: "named"}
		_, body, err := buildRequest(model, nil, "hello")
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"reasoning", "reasoning_effort", "thinking", "output_config"} {
			if _, exists := body[field]; exists {
				t.Fatal("default sent an explicit reasoning instruction", protocol, field)
			}
		}
		model.Reasoning = "none"
		_, body, _ = buildRequest(model, nil, "hello")
		switch protocol {
		case "responses":
			if body["reasoning"].(map[string]any)["effort"] != "none" {
				t.Fatal("explicit off lost")
			}
		case "chat-completions":
			if body["reasoning_effort"] != "none" {
				t.Fatal("explicit off lost")
			}
		case "anthropic":
			if body["thinking"].(map[string]any)["type"] != "disabled" {
				t.Fatal("explicit off lost")
			}
		}
	}
	model := Model{Protocol: "anthropic", MaxOutputTokens: 16384, ThinkingBudget: 8192}
	_, body, _ := buildRequest(model, nil, "hello")
	if body["thinking"].(map[string]any)["budget_tokens"] != 8192 || body["output_config"] != nil {
		t.Fatal("budget confused with named effort")
	}
	for _, effort := range []string{"max", "ultra"} {
		model = Model{Protocol: "responses", MaxOutputTokens: 16384, Reasoning: effort}
		_, body, _ = buildRequest(model, nil, "hello")
		if body["reasoning"].(map[string]any)["effort"] != effort {
			t.Fatal("distinct named effort collapsed")
		}
	}
}
