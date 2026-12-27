package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExplicitExternalCatalog(t *testing.T) {
	tools, err := catalog()
	if err != nil {
		t.Fatal(err)
	}
	admin := oauth.Grant{Actor: &auth.User{Role: "admin"}, Scopes: oauth.Scopes()}
	seen := map[string]bool{}
	for _, item := range tools {
		name := item.mcp.Name
		if seen[name] || !authorized(admin, name) || authorized(oauth.Grant{}, name) {
			t.Fatalf("bad scope or duplicate %q", name)
		}
		seen[name] = true
		schema := item.mcp.InputSchema.(*jsonschema.Schema)
		if schema.Type != "object" || schema.Properties["work_id"] == nil {
			t.Fatalf("invalid envelope for %s", name)
		}
		for _, key := range []string{"description", "reason", "private_output", "private_input_ref", "input_purpose", "credential_ref"} {
			if _, ok := schema.Properties[key]; ok && !(key == "description" && name == "asset_create") {
				t.Fatalf("internal field %s on %s", key, name)
			}
		}
		annotations := item.mcp.Annotations
		if annotations == nil || annotations.OpenWorldHint == nil || annotations.DestructiveHint == nil {
			t.Fatalf("missing tool hints for %s", name)
		}
		switch name {
		case "asset_create", "asset_add_ssh_connection", "database_create_connection", "database_install_driver", "credential_generate_ssh_key":
			if annotations.ReadOnlyHint || annotations.IdempotentHint || *annotations.DestructiveHint || *annotations.OpenWorldHint != (name != "asset_create" && name != "credential_generate_ssh_key") {
				t.Errorf("incorrect registration hints for %s", name)
			}
			if !strings.Contains(item.mcp.Description, "explicit user authorization") || strings.Contains(item.mcp.Description, "private entry") {
				t.Errorf("incorrect external consent guidance for %s", name)
			}
			continue
		case "ssh_issue_certificate", "ssh_revoke_certificate":
			revoke := name == "ssh_revoke_certificate"
			if annotations.ReadOnlyHint || annotations.IdempotentHint != revoke || *annotations.DestructiveHint != revoke || !*annotations.OpenWorldHint {
				t.Errorf("incorrect certificate hints for %s", name)
			}
			continue
		case "memory_save", "memory_delete":
			if annotations.ReadOnlyHint || !*annotations.DestructiveHint || annotations.IdempotentHint {
				t.Errorf("invalid memory hints for %s", name)
			}
			continue
		case "asset_execute_shell", "asset_edit_file", "database_execute_sql", "database_begin_transaction", "database_commit_transaction", "database_rollback_transaction", "execution_close_session", "execution_cancel":
			if annotations.ReadOnlyHint || annotations.IdempotentHint || !*annotations.OpenWorldHint || name != "database_begin_transaction" && !*annotations.DestructiveHint {
				t.Errorf("incorrect mutation hints for %s", name)
			}
			continue
		}
		if !annotations.ReadOnlyHint || !annotations.IdempotentHint || *annotations.DestructiveHint {
			t.Fatalf("unsafe read hints for %s", name)
		}
	}
	if len(seen) != 39 {
		t.Fatalf("unexpected tools: %v", seen)
	}
	for _, name := range []string{"web_search", "web_fetch", "asset_request_private_input", "personal_request_access", "personal_read_file", "personal_copy_list", "personal_copy_file", "execution_open_session", "list_assets"} {
		if seen[name] || authorized(admin, name) {
			t.Errorf("leaked tool %s", name)
		}
	}
}

func TestArgumentsFailClosed(t *testing.T) {
	tools, err := catalog()
	if err != nil {
		t.Fatal(err)
	}
	var list tool
	for _, item := range tools {
		if item.mcp.Name == "asset_list" {
			list = item
		}
	}
	for _, raw := range []string{`null`, `[]`, `{}{}`, `{"offset":1,"offset":2}`, `{"Offset":1}`, `{"offset":-1}`, `{"offset":1.5}`, `{"offset":null}`, `{"work_id":"guess"}`, `{"reason":""}`, `{"private_output":false}`, strings.Repeat(" ", 65<<10) + "{}"} {
		if _, _, err := list.arguments(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted invalid input of length %d", len(raw))
		}
	}
	handle := strings.Repeat("a", 48)
	raw, _ := json.Marshal(map[string]any{"work_id": handle, "offset": 2})
	if got, body, err := list.arguments(raw); err != nil || got != handle || string(body) != `{"offset":2}` {
		t.Fatal("transport metadata reached the backend")
	}
}

func TestExecutionAudit(t *testing.T) {
	for _, check := range []struct{ raw, outcome, change string }{
		{`{"execution_id":"72","running":true,"session":{"id":"98"},"cancel_requested":true}`, "dispatched", ""},
		{`{"execution_id":"72","status":"completed","session":{"id":"98"}}`, "succeeded", ""},
		{`{"execution_id":"72","status":"cancelled","session":{"id":"98"}}`, "unknown", "cancelled"},
		{`{"execution_id":"72","status":"unknown","session":{"id":"98"}}`, "unknown", ""},
	} {
		detail := auth.AuditDetail{Outcome: "succeeded"}
		operation.ApplyExecutionReceipt(&detail, json.RawMessage(check.raw))
		if detail.ExecutionID != 72 || detail.SessionID != "98" || detail.Outcome != check.outcome || detail.ChangeKind != check.change {
			t.Fatalf("incorrect audit receipt %v", detail)
		}
	}
}
