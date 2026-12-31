package aichat

import (
	"encoding/json"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func TestExecutionToolResultOmitsLegacyPolicyReason(t *testing.T) {
	raw := json.RawMessage(`{"denied":true,"reason":"internal policy detail"}`)
	if got := executionToolResult(3, "execute_shell", raw); string(got) != `{"denied":true}` {
		t.Fatalf("policy reason exposed: %s", got)
	}
	if got := executionToolResult(12, "asset_execute_shell", raw); string(got) != `{"denied":true}` {
		t.Fatalf("versioned policy reason exposed: %s", got)
	}
	if got := executionToolResult(11, "execution_open_session", raw); string(got) != `{"denied":true}` {
		t.Fatalf("historical opening tool exposed policy reason: %s", got)
	}
	for _, item := range []struct {
		name string
		raw  json.RawMessage
	}{
		{"list_assets", raw},
		{"execute_shell", json.RawMessage(`{"denied":true,"code":"shell_delete"}`)},
		{"execute_sql", json.RawMessage(`{"result":{"columns":["reason"],"rows":[["customer data"]]}}`)},
		{"database_query_sql", json.RawMessage(`{"result":{"columns":["reason"],"rows":[["customer data"]]}}`)},
		{"execute_shell", json.RawMessage(`{"result":{"stderr":"permission denied","exit_code":1}}`)},
	} {
		if got := executionToolResult(12, item.name, item.raw); string(got) != string(item.raw) {
			t.Fatalf("actual tool data changed: %s", got)
		}
	}
}

func TestCopyCatalogStableAcrossContinuations(t *testing.T) {
	for _, tc := range []struct {
		version int
		source  string
		want    bool
	}{
		{aitools.LatestExecutionVersion, "user", true}, {aitools.LatestExecutionVersion, "execution", true}, {9, "user", false},
	} {
		run := Run{toolVersion: tc.version, turn: Turn{Source: tc.source, Input: "把今天的报表复制到测试机"}}
		found, transfers := 0, 0
		for _, def := range run.executionDefinitions() {
			if def.Name == "asset_import_file" || def.Name == "asset_export_file" {
				transfers++
			}
			if aitools.IsPersonalTool(def.Name) {
				found++
			}
		}
		if tc.want && (found != 4 || transfers != 2) || !tc.want && (found != 0 || transfers != 0) {
			t.Fatalf("%+v: found %d personal and %d asset transfers", tc, found, transfers)
		}
	}
	if copyWorkflowTool("asset_execute_shell") || copyWorkflowTool("asset_edit_file") || !copyWorkflowTool("asset_list_execution_targets") {
		t.Fatal("invalid discovery scope")
	}
}

func TestWorkspaceWorkflowDoesNotFallBackToAssets(t *testing.T) {
	for _, name := range []string{"asset_list", "asset_execute_shell", "asset_read_file", "asset_import_file", "asset_export_file", "personal_read_file", "personal_copy_file", "database_query_sql", "workspace_unknown"} {
		if workspaceWorkflowTool(name) {
			t.Fatalf("unexpected Workspace fallback %q", name)
		}
	}
	for _, name := range []string{"personal_request_access", "workspace_import", "workspace_read_file", "workspace_export", "workspace_execute_shell", "execution_get_output", "execution_cancel"} {
		if !workspaceWorkflowTool(name) {
			t.Fatalf("blocked Workspace operation %q", name)
		}
	}
}
