package auth

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestAuditQueryOptionsReturnStableCodes(t *testing.T) {
	options := AuditQueryOptions()
	actions := make([]string, 0, len(options.Actions))
	for _, choice := range options.Actions {
		actions = append(actions, choice.Value)
	}
	if len(actions) != 414 || !slices.IsSorted(actions) || len(slices.Compact(slices.Clone(actions))) != len(actions) {
		t.Fatalf("expected 414 sorted, unique action codes, got %d", len(actions))
	}
	for _, want := range []string{
		"agent.monitoring_cleanup", "agent.monitoring_cleanup.failed",
		"ai.library.delete", "ai.library.download", "ai.library.settings", "ai.library.upload",
		"ai.workspace.certificate", "ai.workspace.download", "ai.workspace.enroll", "ai.workspace.registration", "ai.workspace.revoke", "ai.workspace.settings",
		"agent.auto_update", "agent.cache.clear", "agent.cache.fill", "agent.update", "asset.remove", "auth.step_up", "auth.step_up.failed",
		"docker.restart.outcome_unknown", "docker.logs.outcome_unknown", "smart.raw.read",
		"database.result.fetch_requested", "execution.facts.completed", "execution.facts.failed",
		"ssh.connection.test", "ssh_gateway.exec.open", "ssh_gateway.exec.close", "ssh_gateway.sftp.open", "ssh_gateway.sftp.close",
		"ssh_gateway.protection.update", "ssh_gateway.protection.update.failed",
		"ssh_gateway.ban.create", "ssh_gateway.ban.create.failed", "ssh_gateway.ban.release", "ssh_gateway.ban.release.failed",
		"ssh_gateway.ban.automatic", "ssh_gateway.ban.observed", "ssh_gateway.ban.expired",
		"files.remove.outcome_unknown", "rdp.space.detach", "terminal.open",
		"user.remove", "mcp.grant.create", "mcp.grant.note", "mcp.grant.permissions", "mcp.grant.renew", "mcp.token.refresh", "mcp.tool.start", "mcp.tool.finish",
		"mcp.docker.read.requested", "mcp.docker.read.completed", "mcp.docker.read.failed",
	} {
		if !slices.Contains(actions, want) {
			t.Errorf("missing current or compatibility action %q", want)
		}
	}
	if slices.Contains(actions, "future.internal.operation") {
		t.Error("unregistered actions must still be queryable without becoming filter options")
	}
	if !slices.Equal(options.Sources, []AuditChoice{{Value: "mcp"}, {Value: "ssh_gateway"}}) {
		t.Fatalf("unexpected audit sources: %+v", options.Sources)
	}
	if len(options.ResourceTypes) != 13 || !knownAuditResourceType("mcp_grant") || !knownAuditResourceType("unknown") || !knownAuditResourceType("") || knownAuditResourceType("other") {
		t.Fatal("resource type filtering is inconsistent with the catalogue")
	}
	encoded, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string][]map[string]string
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"sources", "actions", "resource_types"} {
		for _, choice := range fields[group] {
			if len(choice) != 1 || choice["value"] == "" {
				t.Fatalf("%s choice must expose only the code: %v", group, choice)
			}
		}
	}
}

func TestAuditRecordExposesOnlyEventFacts(t *testing.T) {
	encoded, err := json.Marshal(AuditRecord{Action: "fixture.future.operation", Target: "original-target"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"action_label", "resource_label", "summary"} {
		if _, found := fields[name]; found {
			t.Errorf("record exposes display field %s", name)
		}
	}
	if string(fields["action"]) != `"fixture.future.operation"` || string(fields["target"]) != `"original-target"` {
		t.Fatal("record must preserve the raw action and target")
	}
}
