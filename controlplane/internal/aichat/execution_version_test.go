package aichat

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func TestExecutionToolVersionsPreserveLegacyCatalog(t *testing.T) {
	if aitools.FirstExecutionVersion != 3 || aitools.NamespacedVersion != 4 {
		t.Fatal("execution tool versions changed without an explicit compatibility update")
	}
	legacy := executionDefinitionsForVersion(aitools.FirstExecutionVersion)
	current := executionDefinitionsForVersion(aitools.NamespacedVersion)
	if len(legacy) != 14 || len(current) != 16 {
		t.Fatal("legacy execution catalog changed")
	}
	if !reflect.DeepEqual(legacy[:5], aitools.Definitions()) {
		t.Fatal("the five existing read tools changed")
	}
	for _, definition := range legacy {
		if definition.Name == "query_sql" || definition.Name == "get_database_session_context" {
			t.Fatal("V3 unexpectedly gained a V4 database tool")
		}
	}
	query := current[len(legacy)]
	if query.Name != "database_query_sql" {
		t.Fatal("V4 is missing the independent query")
	}
	var schema struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(query.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Properties) != 2 || schema.Properties["database_id"] == nil || schema.Properties["sql"] == nil || !reflect.DeepEqual(schema.Required, []string{"database_id", "sql"}) || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatal("query SQL must take only the database ID and SQL, without a session")
	}
	sessionContext := current[len(legacy)+1]
	if sessionContext.Name != "database_get_session_context" {
		t.Fatal("V4 is missing database session context")
	}
	schema.Properties = nil
	schema.Required = nil
	schema.AdditionalProperties = nil
	if err := json.Unmarshal(sessionContext.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Properties) != 1 || schema.Properties["session_id"] == nil || !reflect.DeepEqual(schema.Required, []string{"session_id"}) || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatal("database session context must take only the original session ID")
	}
	for _, version := range []int{0, aitools.Version, aitools.LatestExecutionVersion + 1, -1} {
		if aitools.IsExecutionVersion(version) || executionDefinitionsForVersion(version) != nil || aitools.IsExecutionTool(version, "query_sql") || aitools.IsExecutionTool(version, "get_database_session_context") {
			t.Fatalf("unsupported execution version %d accepted", version)
		}
	}
	for _, name := range []string{"database_query_sql", "database_get_session_context"} {
		if aitools.IsExecutionTool(aitools.FirstExecutionVersion, name) || !aitools.IsExecutionTool(aitools.NamespacedVersion, name) {
			t.Fatalf("%s dispatch is not bound to V4", name)
		}
	}
	if !aitools.IsExecutionTool(aitools.FirstExecutionVersion, "execute_sql") || !aitools.IsExecutionTool(aitools.NamespacedVersion, "database_execute_sql") || aitools.IsExecutionTool(aitools.NamespacedVersion, "execute_sql") {
		t.Fatal("execution dispatch ignored the declared versioned name")
	}
	for _, definition := range legacy {
		if _, declared := aitools.BackendAction(aitools.NamespacedVersion, definition.Name); declared {
			t.Fatalf("V4 accepted undeclared legacy name %s", definition.Name)
		}
	}
}

func TestV4ToolNamesResolveOnlyDeclaredBackendActions(t *testing.T) {
	expected := []string{
		"asset_list", "asset_get_metrics", "asset_get_metric_history", "database_list", "database_get_schema",
		"asset_list_execution_targets", "execution_open_session", "execution_get_status", "database_begin_transaction",
		"database_commit_transaction", "database_rollback_transaction", "execution_close_session", "asset_execute_shell",
		"database_execute_sql", "database_query_sql", "database_get_session_context",
	}
	definitions := executionDefinitionsForVersion(aitools.NamespacedVersion)
	legacy := executionDefinitionsForVersion(aitools.FirstExecutionVersion)
	valid := regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	seen := map[string]bool{}
	for index, name := range expected {
		if definitions[index].Name != name || !valid.MatchString(name) || seen[name] {
			t.Fatalf("invalid V4 catalog name %q", definitions[index].Name)
		}
		seen[name] = true
		action, declared := aitools.BackendAction(aitools.NamespacedVersion, name)
		if !declared || index < len(legacy) && action != legacy[index].Name {
			t.Fatalf("%s resolved to the wrong backend action %q", name, action)
		}
		if index < len(legacy) && (!reflect.DeepEqual(definitions[index].Parameters, json.RawMessage(aitools.NamespacedText(string(legacy[index].Parameters)))) || definitions[index].Description != aitools.NamespacedText(legacy[index].Description)) {
			t.Fatalf("%s changed its contract beyond versioned tool references", name)
		}
	}
	for _, name := range []string{"query_sql", "get_database_session_context", "database.query_sql", "asset_unknown", ""} {
		if _, declared := aitools.BackendAction(aitools.NamespacedVersion, name); declared {
			t.Fatalf("undeclared name %q dispatched", name)
		}
	}
}

func TestIndependentQueryPromptDoesNotChangeV3(t *testing.T) {
	for _, prompt := range []string{DefaultPrompt, ToolPrompt, "Custom administrator instructions referencing execute_sql."} {
		legacy := executionSystemPrompt(prompt)
		if got := executionSystemPromptForVersion(prompt, aitools.FirstExecutionVersion); got != legacy {
			t.Fatal("V3 prompt changed")
		}
		current := executionSystemPromptForVersion(prompt, aitools.NamespacedVersion)
		expected := aitools.NamespacedText(executionPrompt + "\n\n" + independentQueryPrompt + "\n\n" + databaseSessionContextPrompt)
		if !isBuiltinPrompt(prompt) {
			expected = prompt + "\n\nSession tool boundaries: " + expected
		}
		if current != expected {
			t.Fatal("V4 lost the original prompt or query boundary")
		}
		for _, boundary := range []string{"fresh connection", "uncommitted changes", "temporary tables", "session settings", "unknown COMMIT", "bypass its refusal", "database_get_session_context", "database_query_sql", "do not assume", "may change before the next execution", "not a safety guarantee"} {
			if !strings.Contains(current, boundary) {
				t.Errorf("V4 prompt omitted %q", boundary)
			}
		}
	}
}

func TestExecutionToolVersionsKeepNativeSQLHistory(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			var items []json.RawMessage
			switch protocol {
			case "responses":
				items = []json.RawMessage{
					json.RawMessage(`{"type":"reasoning","encrypted_content":"opaque-sql-state","summary":[]}`),
					json.RawMessage(`{"type":"function_call","call_id":"sql-call","name":"execute_sql","arguments":"{\"session_id\":\"12\",\"sql\":\"SELECT 1\"}"}`),
					json.RawMessage(`{"type":"function_call_output","call_id":"sql-call","output":"{\"transaction_state\":\"transaction\"}"}`),
				}
			case "chat-completions":
				items = []json.RawMessage{
					json.RawMessage(`{"role":"assistant","content":null,"reasoning_content":"opaque-sql-state","tool_calls":[{"id":"sql-call","type":"function","function":{"name":"execute_sql","arguments":"{\"session_id\":\"12\",\"sql\":\"SELECT 1\"}"}}]}`),
					json.RawMessage(`{"role":"tool","tool_call_id":"sql-call","content":"{\"transaction_state\":\"transaction\"}"}`),
				}
			case "anthropic":
				items = []json.RawMessage{
					json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"Prior SQL decision","signature":"opaque-sql-state"},{"type":"tool_use","id":"sql-call","name":"execute_sql","input":{"session_id":"12","sql":"SELECT 1"}}]}`),
					json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"sql-call","content":"{\"transaction_state\":\"transaction\"}"}]}`),
				}
			}
			for _, version := range []int{aitools.FirstExecutionVersion, aitools.NamespacedVersion} {
				nativeItems := items
				if version == aitools.NamespacedVersion {
					nativeItems = make([]json.RawMessage, len(items))
					for index, item := range items {
						nativeItems[index] = json.RawMessage(strings.ReplaceAll(string(item), "execute_sql", "database_execute_sql"))
					}
				}
				native := mustJSON(nativeHistory{Version: 1, Items: nativeItems})
				history := []Turn{{Input: "Read in the original transaction", Status: "completed", native: native}}
				model := Model{Protocol: protocol, Model: "fixture", SystemPrompt: executionSystemPromptForVersion(DefaultPrompt, version), MaxOutputTokens: 4096}
				_, body, err := buildRequest(model, history, "continue", requestOptions{definitions: executionDefinitionsForVersion(version)})
				if err != nil {
					t.Fatal(err)
				}
				field := "messages"
				if protocol == "responses" {
					field = "input"
				}
				var replay []json.RawMessage
				if err := json.Unmarshal(mustJSON(body[field]), &replay); err != nil {
					t.Fatal(err)
				}
				start := 2
				if protocol == "anthropic" {
					start = 1
				}
				if len(replay) != start+len(nativeItems)+1 || !reflect.DeepEqual(normalize(mustJSON(nativeItems)), normalize(mustJSON(replay[start:len(replay)-1]))) {
					t.Fatalf("V%d rewrote %s native SQL history", version, protocol)
				}
				tools := string(mustJSON(body["tools"]))
				for _, name := range []string{"database_query_sql", "database_get_session_context"} {
					if strings.Contains(tools, `"`+name+`"`) != (version == aitools.NamespacedVersion) {
						t.Fatalf("V%d declared the wrong SQL catalog for %s", version, protocol)
					}
				}
			}
		})
	}
}

func TestPrivateInputToolUsesOnlyPublicMetadata(t *testing.T) {
	const name = "asset_request_private_input"
	if aitools.IsExecutionTool(11, name) || !aitools.IsExecutionTool(12, name) {
		t.Fatal("unexpected private input tool version")
	}
	for _, def := range executionDefinitionsForVersion(12) {
		if def.Name != name {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Additional *bool                      `json:"additionalProperties"`
		}
		if err := json.Unmarshal(def.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		if len(schema.Properties) != 3 || schema.Additional == nil || *schema.Additional {
			t.Fatal("private input requests must only accept public metadata")
		}
		for _, key := range []string{"host_id", "kind", "purpose"} {
			if schema.Properties[key] == nil {
				t.Fatalf("missing %s", key)
			}
		}
		return
	}
	t.Fatal("missing private input tool")
}
