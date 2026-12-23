package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

func TestExplicitExternalCatalog(t *testing.T) {
	tools, err := catalog()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range tools {
		name := item.mcp.Name
		if seen[name] || !authorized(oauth.Grant{Scopes: oauth.Scopes()}, name) || authorized(oauth.Grant{}, name) {
			t.Fatalf("bad scope or duplicate %q", name)
		}
		seen[name] = true
		schema := item.mcp.InputSchema.(*jsonschema.Schema)
		if schema.Type != "object" || schema.Properties["work_id"] == nil {
			t.Fatalf("invalid envelope for %s", name)
		}
		for _, key := range []string{"description", "reason", "private_output", "private_input_ref", "input_purpose", "credential_ref"} {
			if _, ok := schema.Properties[key]; ok {
				t.Fatalf("internal field %s on %s", key, name)
			}
		}
		annotations := item.mcp.Annotations
		if annotations == nil || annotations.OpenWorldHint == nil || annotations.DestructiveHint == nil {
			t.Fatalf("missing tool hints for %s", name)
		}
		if !annotations.ReadOnlyHint || !annotations.IdempotentHint || *annotations.DestructiveHint {
			t.Fatalf("unsafe read hints for %s", name)
		}
	}
	if len(seen) != 7 {
		t.Fatalf("unexpected tools: %v", seen)
	}
	for _, name := range []string{"asset_request_private_input", "personal_request_access", "personal_read_file", "personal_copy_list", "personal_copy_file", "execution_open_session", "list_assets"} {
		if seen[name] || authorized(oauth.Grant{Scopes: oauth.Scopes()}, name) {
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
