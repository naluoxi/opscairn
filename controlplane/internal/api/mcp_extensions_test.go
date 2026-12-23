package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

func (f *mcpFixture) configureWeb(t *testing.T) {
	t.Helper()
	key, version := "local-fixture", idgen.Long(0)
	if _, err := f.settings.SaveWebSearch(t.Context(), f.admin, systemsettings.WebSearchInput{Version: &version, MaxResults: 2, APIKey: &key}); err != nil {
		t.Fatal(err)
	}
}

func TestMCPExternalCatalog(t *testing.T) {
	f := newMCPFixture(t)
	id := f.addDatabase(t, "catalog")
	full := f.issueWithDatabases(t, f.admin, "monitor shell files.read files.write database.read database.write memory alerts web", `["101"]`, fmt.Sprintf(`["%s"]`, id))
	if got := len(f.rpc(t, full, "", nil).Result.Tools); got != 28 {
		t.Fatalf("unconfigured web tools, got %d", got)
	}
	f.configureWeb(t)
	tools := f.rpc(t, full, "", nil).Result.Tools
	if len(tools) != 30 {
		t.Fatalf("incomplete catalog, got %d", len(tools))
	}
	monitor := f.issue(t, f.admin, "monitor", `["101"]`)
	web := f.issue(t, f.admin, "web", "[]")
	for _, tool := range tools {
		// Direct calls must also fail for valid but unrelated grants.
		limited := web
		if tool.Name == "web_search" || tool.Name == "web_fetch" {
			limited = monitor
		}
		f.reject(t, full, tool.Name, map[string]any{"reason": "unknown"})
		if f.rpc(t, limited, tool.Name, map[string]any{}).Error == nil {
			t.Errorf("%s outside grant", tool.Name)
		}
	}
	for _, name := range []string{"asset_request_private_input", "personal_request_access", "personal_read_file", "personal_copy_list", "personal_copy_file", "execution_open_session"} {
		if f.rpc(t, full, name, map[string]any{}).Error == nil {
			t.Errorf("internal tool exposed: %s", name)
		}
	}
	var calls int
	if err := f.db.QueryRow("SELECT count(*) FROM mcp_tool_calls").Scan(&calls); err != nil || calls != 0 {
		t.Fatal("invalid or unauthorized tool call reached dispatch", err)
	}
}

func TestMCPMemoryGrantAndVersion(t *testing.T) {
	f := newMCPFixture(t)
	grant := f.issue(t, f.admin, "memory", `["101"]`)
	excluded := f.issue(t, f.admin, "memory", `["102"]`)
	save := map[string]any{"kind": "personal", "content": "Use the staging read replica", "related_host_ids": []string{"101"}}
	f.reject(t, excluded, "memory_save", save)
	data, _ := f.invoke(t, grant, "memory_save", save)
	var created memory.Mutation
	if json.Unmarshal(data, &created) != nil || created.Entry.ID == 0 || created.Entry.Source.Kind != "mcp" || created.Entry.Source.ToolCallID != "" {
		t.Fatal("invalid memory provenance")
	}
	id := fmt.Sprint(created.Entry.ID)
	read := map[string]any{"memory_id": id}
	f.reject(t, excluded, "memory_read", read)
	data, _ = f.invoke(t, excluded, "memory_list", map[string]any{})
	if bytes.Contains(data, []byte(id)) || bytes.Contains(data, []byte("replica")) {
		t.Fatal("unselected related host visible")
	}
	f.invoke(t, grant, "memory_read", read)
	edit := map[string]any{"memory_id": id, "expected_version": "1", "content": "Check staging replica lag"}
	f.invoke(t, grant, "memory_save", edit)
	if err := f.rpc(t, grant, "memory_save", edit).Result.StructuredContent.Error; err == nil || err.Code != "version_conflict" {
		t.Fatal("missing version conflict")
	}
	remove := map[string]any{"memory_id": id, "expected_version": "2"}
	f.reject(t, excluded, "memory_delete", remove)
	f.invoke(t, grant, "memory_delete", remove)
	var valid bool
	if err := f.db.QueryRow(`SELECT count(*)=3 AND bool_and(v.source_kind='mcp' AND c.tool LIKE 'memory_%')
 FROM memory_entry_versions v JOIN mcp_tool_calls c ON c.id::text=v.tool_call_id`).Scan(&valid); err != nil || !valid {
		t.Fatal("memory source did not resolve to call", err)
	}
	if err := f.db.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM mcp_web_contexts)").Scan(&valid); err != nil || !valid {
		t.Fatal("disclosure history stored without web scope", err)
	}
}

func TestMCPWebHistoryAcrossWorkAndCleanup(t *testing.T) {
	f := newMCPFixture(t)
	f.configureWeb(t)
	grant := f.issue(t, f.admin, "monitor memory web", `["101"]`)
	_, work := f.invoke(t, grant, "asset_list", map[string]any{})
	const term = "Synthetic disclosure check"
	_, other := f.invoke(t, grant, "memory_save", map[string]any{"kind": "personal", "content": term})
	if work == other {
		t.Fatal("independent tasks reused work ID")
	}
	var sealed []byte
	if err := f.db.QueryRow("SELECT encrypted_terms FROM mcp_web_contexts").Scan(&sealed); err != nil || len(sealed) == 0 || bytes.Contains(sealed, []byte("fixture-a")) || bytes.Contains(sealed, []byte(term)) {
		t.Fatal("unencrypted history", err)
	}
	// Each request omits the work ID. Both tasks remain covered by the grant.
	for _, tc := range []struct{ name, field, value string }{
		{"web_search", "query", term},
		{"web_search", "query", "fixture-a documentation"},
		{"web_fetch", "url", "https://example.org/fixture-a"},
	} {
		reply := f.rpc(t, grant, tc.name, map[string]any{tc.field: tc.value})
		err := reply.Result.StructuredContent.Error
		if !reply.Result.IsError || err == nil || err.Code != "public_input_required" || err.Reason != "web_disclosure_rejected" || err.Category != "protected_context" {
			t.Errorf("missing disclosure rejection on %s: %v", tc.name, err)
		}
	}
	for _, sql := range []string{"UPDATE mcp_web_contexts SET encrypted_terms='invalid'", "UPDATE mcp_web_contexts SET encrypted_terms=NULL"} {
		if _, err := f.db.Exec(sql); err != nil {
			t.Fatal(err)
		}
		f.reject(t, grant, "web_search", map[string]any{"query": "public documentation"})
		f.invoke(t, grant, "asset_list", map[string]any{})
		if err := f.db.QueryRow("SELECT encrypted_terms FROM mcp_web_contexts").Scan(&sealed); err != nil || sealed != nil {
			t.Fatal("unrecoverable history was replaced by incomplete terms", err)
		}
		f.reject(t, grant, "web_search", map[string]any{"query": "public documentation"})
	}
	live, err := f.service.Validate(t.Context(), grant)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.RevokeGrant(t.Context(), f.admin, live.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Expire(t.Context()); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.db.QueryRow("SELECT count(*) FROM mcp_web_contexts").Scan(&rows); err != nil || rows != 0 {
		t.Fatal("revoked context retained", err)
	}
}
