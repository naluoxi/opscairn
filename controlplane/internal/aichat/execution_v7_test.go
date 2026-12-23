package aichat

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func TestV7LocalEditsPreserveOlderCatalogs(t *testing.T) {
	legacy := executionDefinitionsForVersion(6)
	current := executionDefinitionsForVersion(7)
	if len(current) != 20 || !reflect.DeepEqual(current[:18], legacy[:18]) {
		t.Fatal("V7 changed unrelated execution tools")
	}
	if len(legacy) != 20 || legacy[18].Name != "asset_read_file" || legacy[19].Name != "asset_edit_file" ||
		!strings.Contains(string(legacy[19].Parameters), `"content"`) || strings.Contains(string(legacy[19].Parameters), `"old_string"`) {
		t.Fatal("V6 file tools changed")
	}
	var schema struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties bool                       `json:"additionalProperties"`
	}
	if err := json.Unmarshal(current[19].Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.AdditionalProperties || schema.Properties["content"] != nil || schema.Properties["old_string"] == nil || schema.Properties["new_string"] == nil || schema.Properties["replace_all"] == nil {
		t.Fatal("V7 must expose only exact replacement arguments")
	}
	if !reflect.DeepEqual(schema.Required, []string{"session_id", "description", "reason", "snapshot_id", "old_string", "new_string"}) {
		t.Fatal("V7 must require both strings while allowing an empty replacement")
	}
	for _, name := range []string{"asset_read_file", "asset_edit_file"} {
		if !aitools.IsExecutionTool(6, name) || !aitools.IsExecutionTool(7, name) || aitools.IsExecutionTool(5, name) {
			t.Fatal("file tool version routing changed")
		}
	}
}

func TestV7PromptRequiresDedicatedReadAndConfirmedEditBaseline(t *testing.T) {
	legacy := executionSystemPromptForVersion(DefaultPrompt, 6)
	current := executionSystemPromptForVersion(DefaultPrompt, 7)
	if !strings.Contains(legacy, "replace the complete file") || strings.Contains(current, "replace the complete file") {
		t.Fatal("V7 local-edit guidance overwrote V6 or retained whole-file instructions")
	}
	for _, expected := range []string{"old_string", "new_string", "replace_all defaults to false", "Shell cat", "returned new snapshot_id", "fresh dedicated Read", "Never reuse an old approval", "OPSCAIRN_GENERATED_SECRET"} {
		if !strings.Contains(current, expected) {
			t.Fatalf("V7 is missing %q", expected)
		}
	}
}
