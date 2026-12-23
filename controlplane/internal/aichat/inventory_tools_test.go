package aichat

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func TestV9InventoryCatalogPreservesOlderTools(t *testing.T) {
	previous := executionDefinitionsForVersion(8)
	current := executionDefinitionsForVersion(9)
	if len(current) != 27 || len(previous) != 24 {
		t.Fatal("unexpected inventory catalog size")
	}
	for i := range previous {
		if previous[i].Name == "asset_list" {
			if !reflect.DeepEqual(previous[i].Parameters, current[i].Parameters) || !strings.HasPrefix(current[i].Description, previous[i].Description) {
				t.Fatal("asset listing contract was replaced")
			}
			continue
		}
		if !reflect.DeepEqual(previous[i], current[i]) {
			t.Fatalf("V8 tool changed: %s", previous[i].Name)
		}
	}
	for _, definition := range aitools.InventoryDefinitions() {
		for version := 0; version < 9; version++ {
			if _, ok := aitools.BackendAction(version, definition.Name); ok {
				t.Fatal("inventory tool leaked into old catalog", version, definition.Name)
			}
		}
		if action, ok := aitools.BackendAction(9, definition.Name); !ok || action != definition.Name || aitools.IsExecutionTool(9, definition.Name) {
			t.Fatal("read-only tool routed into execution approvals")
		}
	}
	if strings.Contains(executionSystemPromptForVersion(DefaultPrompt, 8), "asset_docker_read") || !strings.Contains(executionSystemPromptForVersion(DefaultPrompt, 9), "never return logs") {
		t.Fatal("inventory prompt version boundary")
	}
	raw, _ := json.Marshal(aitools.Call{Name: "asset_docker_read", SessionToken: "private-session-token"})
	if strings.Contains(string(raw), "private-session-token") {
		t.Fatal("internal session token serialized")
	}
}
