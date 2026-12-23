package aichat

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func executionDefinitionsForVersion(version int) []aitools.Definition {
	return aitools.ExecutionDefinitions(version, operation.RequestApproval)
}

func TestFullAccessShellReasonKeepsOlderCatalogs(t *testing.T) {
	for _, version := range []int{3, 4, 5, 6, 7, 8, 9, 11} {
		if !reflect.DeepEqual(executionDefinitionsForVersion(version), aitools.ExecutionDefinitions(version, operation.FullAccess)) {
			t.Errorf("Full Access changed the legacy V%d catalog", version)
		}
	}
	version := aitools.LatestExecutionVersion
	current := executionDefinitionsForVersion(version)
	full := aitools.ExecutionDefinitions(version, operation.FullAccess)
	if len(current) != len(full) {
		t.Fatal("Full Access changed the tool count")
	}
	for i, tool := range full {
		if tool.Name != "asset_execute_shell" && !reflect.DeepEqual(tool, current[i]) {
			t.Errorf("Full Access changed the unrelated tool %s", tool.Name)
		}
	}
}

func TestInlineSessionCatalogPreservesV11(t *testing.T) {
	old := executionDefinitionsForVersion(11)
	current := executionDefinitionsForVersion(12)
	if len(old) != 31 || len(current) != 32 {
		t.Fatalf("unexpected catalogue sizes %d, %d", len(old), len(current))
	}
	byName := make(map[string]aitools.Definition)
	for _, d := range old {
		byName[d.Name] = d
	}
	alternatives := map[string]string{
		"asset_execute_shell":        "host_id",
		"asset_read_file":            "host_id",
		"database_execute_sql":       "database_id",
		"database_begin_transaction": "database_id",
	}
	for _, d := range current {
		if d.Name == "execution_list" || d.Name == "asset_request_private_input" {
			if _, existed := byName[d.Name]; existed || !aitools.IsExecutionTool(12, d.Name) || aitools.IsExecutionTool(11, d.Name) || aitools.IsExecutionTool(aitools.AlertVersion, d.Name) {
				t.Fatalf("%s must appear only in the current ordinary catalog", d.Name)
			}
			continue
		}
		prior, ok := byName[d.Name]
		if !ok || d.Name == "execution_open_session" {
			t.Fatalf("unexpected V12 tool %s", d.Name)
		}
		type schema struct {
			Properties map[string]map[string]any `json:"properties"`
			Required   []string                  `json:"required"`
		}
		var before, now schema
		if json.Unmarshal(prior.Parameters, &before) != nil || json.Unmarshal(d.Parameters, &now) != nil {
			t.Fatalf("invalid tool schema %s", d.Name)
		}
		if d.Name == "asset_execute_shell" {
			for _, key := range []string{"private_input_ref", "input_purpose"} {
				if before.Properties[key] != nil || now.Properties[key]["type"] != "string" || slices.Contains(now.Required, key) {
					t.Fatalf("%s must be optional and exclusive to V12", key)
				}
			}
		}
		if before.Properties["reason"] != nil {
			for key, expected := range map[string]string{"reason": aitools.ApprovalReasonDescription, "description": aitools.ApprovalActionDescription} {
				if now.Properties[key]["description"] != expected || before.Properties[key]["description"] == expected {
					t.Fatalf("wrong %s guidance for %s", key, d.Name)
				}
				if old, ok := before.Properties[key]["description"]; ok {
					now.Properties[key]["description"] = old
				} else {
					delete(now.Properties[key], "description")
				}
			}
		}
		field, changed := alternatives[d.Name]
		if !changed {
			if d.Description != prior.Description || !reflect.DeepEqual(now, before) {
				t.Fatalf("unrelated tool contract changed: %s", d.Name)
			}
			continue
		}
		if !slices.Contains(before.Required, "session_id") || slices.Contains(now.Required, "session_id") ||
			now.Properties["session_id"] == nil || now.Properties[field] == nil || before.Properties[field] != nil {
			t.Fatalf("unexpected target schema for %s", d.Name)
		}
		for _, key := range []string{"description", "reason"} {
			if slices.Contains(now.Required, key) != slices.Contains(before.Required, key) {
				t.Fatalf("changed %s requirement in %s", key, d.Name)
			}
		}
	}
	if _, ok := aitools.BackendAction(11, "execution_open_session"); !ok {
		t.Fatal("V11 lost the opening tool")
	}
	if _, ok := aitools.BackendAction(12, "execution_open_session"); ok {
		t.Fatal("V12 accepts undeclared opening tool")
	}
	for _, v := range []int{11, 12} {
		if _, ok := aitools.BackendAction(v, "personal_copy_file"); !ok {
			t.Fatalf("V%d lost copy tool", v)
		}
	}
}

func TestApprovalQuestionGuidanceIsLimitedToCurrentCatalog(t *testing.T) {
	for _, version := range []int{5, 7, 11, 12} {
		prompt := executionSystemPromptForVersion(DefaultPrompt, version)
		question := strings.Contains(prompt, "one short first-person permission question")
		if question != (version == 12) || strings.Contains(prompt, legacyExecutionIntentPrompt) != (version < 12) {
			t.Fatalf("unexpected approval guidance in V%d", version)
		}
	}
	if !strings.Contains(executionSystemPromptForVersion(DefaultPrompt, 12), "是否允许我") || !strings.Contains(aitools.ApprovalReasonDescription, "May I") {
		t.Fatal("missing localized permission question examples")
	}
}

func TestCurrentShellToolDistinguishesTransportState(t *testing.T) {
	for _, definition := range executionDefinitionsForVersion(aitools.LatestExecutionVersion) {
		if definition.Name != "asset_execute_shell" {
			continue
		}
		for _, want := range []string{
			"Agent execution retains its working directory (cwd), variables, and functions in the same shell",
			"Use Windows PowerShell for Windows Agent targets and POSIX /bin/sh for Linux or macOS",
			"specify an absolute drive or UNC path",
			"SSH uses a new POSIX shell each call",
			"For SSH, session_id reuses only the target binding",
			"Put SSH steps that depend on those changes in the same call",
			"capture and report each probe's output and exit code separately",
			"do not use exit, exec",
			"use an explicit subshell and exit there",
			"Keep directory and variable changes that must persist in the outer Shell",
			"omit host_id, transport, connection_id, and cwd",
			"private_output=true uses an isolated child at the actual session cwd",
		} {
			if !strings.Contains(definition.Description, want) {
				t.Errorf("current Shell description lacks %q", want)
			}
		}
		if strings.Contains(definition.Description, "Normal mode preserves the original Shell state") {
			t.Error("current Shell description implies that both transports preserve the Shell")
		}
		return
	}
	t.Fatal("current catalogue lacks asset_execute_shell")
}

func TestApprovalQuestionExplainsActionWithoutRepeatingCommand(t *testing.T) {
	texts := map[string]string{"main prompt": executionSystemPromptForVersion(DefaultPrompt, 12)}
	for _, def := range executionDefinitionsForVersion(12) {
		if def.Name != "asset_execute_shell" && def.Name != "database_execute_sql" {
			continue
		}
		var schema struct {
			Properties map[string]struct{ Description string } `json:"properties"`
		}
		if err := json.Unmarshal(def.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		texts[def.Name] = schema.Properties["reason"].Description
	}
	for _, source := range []string{"main prompt", "asset_execute_shell", "database_execute_sql"} {
		for _, want := range []string{"actual target asset", "purpose in plain language", "command or SQL is shown separately", "Do not quote it or use its syntax as the reason"} {
			if !strings.Contains(texts[source], want) {
				t.Errorf("%s lacks approval guidance %q", source, want)
			}
		}
	}
	if !strings.Contains(texts["main prompt"], "是否允许我重载应用服务器上的 Nginx，使新的站点配置生效？") {
		t.Fatal("missing Chinese example describing the asset and purpose in the user's terms")
	}
}
