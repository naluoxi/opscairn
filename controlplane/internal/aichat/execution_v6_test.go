package aichat

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func TestV6AddsGenericFilesAndPrivateShellWithoutDatabaseAdapters(t *testing.T) {
	previous := executionDefinitionsForVersion(aitools.BackgroundVersion)
	current := executionDefinitionsForVersion(6)
	if len(previous) != 18 || len(current) != 20 {
		t.Fatal("unexpected versioned execution catalogs")
	}
	for index, definition := range current {
		if index < len(previous) && definition.Name != previous[index].Name {
			t.Fatal("V6 changed an existing public tool name")
		}
		if strings.Contains(definition.Name, "local_database") || strings.Contains(definition.Name, "database_account") {
			t.Fatal("V6 added an application-specific database tool")
		}
		action, ok := aitools.BackendAction(6, definition.Name)
		if !ok || action == "" {
			t.Fatalf("undeclared tool %s", definition.Name)
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if json.Unmarshal(definition.Parameters, &schema) != nil {
			t.Fatal("invalid tool schema")
		}
		if definition.Name == "asset_execute_shell" {
			if schema.Properties["private_output"] == nil || schema.Properties["credential_ref"] == nil {
				t.Fatal("generic Shell lacks the private delivery channel")
			}
			if schema.Properties["secret"] != nil || schema.Properties["password"] != nil {
				t.Fatal("model schema exposes backend secret material")
			}
			var old struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			}
			if json.Unmarshal(previous[index].Parameters, &old) != nil || old.Properties["private_output"] != nil || !reflect.DeepEqual(old.Required, schema.Required) {
				t.Fatal("private output changed the legacy Shell contract")
			}
		}
		if definition.Name == "asset_edit_file" {
			var path struct {
				Type        string `json:"type"`
				Description string `json:"description"`
			}
			if json.Unmarshal(schema.Properties["path"], &path) != nil || path.Type != "string" || !strings.Contains(path.Description, "snapshot_id") {
				t.Fatal("file editor lacks an optional path explicitly bound to its snapshot")
			}
			if !reflect.DeepEqual(schema.Required, []string{"session_id", "description", "reason", "snapshot_id", "content"}) {
				t.Fatal("optional file path changed the required editing inputs")
			}
		}
		if index >= len(previous) {
			if _, ok := aitools.BackendAction(5, definition.Name); ok || !aitools.IsExecutionTool(6, definition.Name) {
				t.Fatal("generic files escaped the V6 catalog boundary")
			}
		}
	}
}

func TestExecutionPromptDefinesTrustedAdministratorFullAccess(t *testing.T) {
	prompt := executionSystemPromptForVersion(DefaultPrompt, 6)
	for _, expected := range []string{
		"without independent review, per-operation approval, or command-content restrictions",
		"Native database tools retain their independent ACL",
		"OPSCAIRN_GENERATED_SECRET",
		"file descriptor 3",
		"Private output changes the delivery channel, not the approval mode",
		"Five minutes is a synchronous waiting threshold",
	} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("V6 prompt lost %q", expected)
		}
	}
	for _, obsolete := range []string{"in every mode", "always requires human final approval", "sends uncertain operations for independent review"} {
		if strings.Contains(prompt, obsolete) {
			t.Fatalf("prompt retained obsolete approval rule %q", obsolete)
		}
	}
}
