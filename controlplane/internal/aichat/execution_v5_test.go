package aichat

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func TestV5ExecutionDescriptionsAndIdentityTools(t *testing.T) {
	legacy := executionDefinitionsForVersion(aitools.NamespacedVersion)
	current := executionDefinitionsForVersion(aitools.BackgroundVersion)
	if aitools.BackgroundVersion != 5 || len(legacy) != 16 || len(current) != 18 {
		t.Fatal("unexpected versioned execution catalogs")
	}
	for index, definition := range current {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		if index < len(legacy) && definition.Name != legacy[index].Name {
			t.Fatal("V5 changed an existing public tool name")
		}
		switch definition.Name {
		case "asset_execute_shell", "database_execute_sql", "database_query_sql", "execution_open_session", "database_commit_transaction":
			if schema.Properties["description"] == nil || schema.Properties["reason"] == nil || !strings.Contains(strings.Join(schema.Required, ","), "description,reason") {
				t.Fatalf("%s lacks sealed purpose fields", definition.Name)
			}
		case "execution_get_output", "execution_cancel":
			count := 1
			if definition.Name == "execution_get_output" {
				count++
				if schema.Properties["wait"] == nil {
					t.Fatal("missing wait flag")
				}
			}
			if len(schema.Properties) != count || schema.Properties["execution_id"] == nil || !reflect.DeepEqual(schema.Required, []string{"execution_id"}) {
				t.Fatalf("%s is not bound to an exact execution ID", definition.Name)
			}
			if _, ok := aitools.BackendAction(aitools.NamespacedVersion, definition.Name); ok {
				t.Fatal("V4 gained an undeclared V5 tool")
			}
		}
	}
	for _, phrase := range []string{"execution_id from startup", "Five minutes is a synchronous waiting threshold", "not new user requests or approval", "description", "reason"} {
		if !strings.Contains(executionSystemPromptForVersion(DefaultPrompt, aitools.BackgroundVersion), phrase) {
			t.Fatalf("V5 prompt omitted %q", phrase)
		}
	}
}

func TestIncompleteHistoryRetainsStatusAndSessionWithoutRawSecrets(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		turn := Turn{Input: "1", Output: "partial visible reply", Status: "failed", Error: "执行结果未知",
			native: json.RawMessage(`{"encrypted_content":"failed-native"}`),
			Tools:  []ToolView{{Name: "asset_execute_shell", Status: "interrupted", Arguments: json.RawMessage(`{"session_id":"12","command":"SECRET_PASSWORD=do-not-forward"}`)}}}
		raw := string(portableHistory(protocol, turn))
		for _, expected := range []string{"Historical turn status: failed", "partial visible reply", "interrupted", "session_id", "12", "No confirmed result"} {
			if !strings.Contains(raw, expected) {
				t.Fatalf("%s lost %q", protocol, expected)
			}
		}
		if strings.Contains(raw, "failed-native") || strings.Contains(raw, "do-not-forward") {
			t.Fatal("portable incomplete history forwarded opaque or raw secret arguments")
		}
	}
}
