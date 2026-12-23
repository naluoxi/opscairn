package memory

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

type testHosts map[idgen.ID]bool

func (h testHosts) AllowsHost(id idgen.ID) bool { return h[id] }

func TestScopedMemoryPaginationAndAssociations(t *testing.T) {
	f := newFixture(t)
	scope := testHosts{901: true}
	plain := f.save(t, f.admin, SaveInput{Kind: Personal, Content: "priority plain"}, "plain")
	visible := f.save(t, f.admin, SaveInput{Kind: Machine, HostID: 901, Content: "priority allowed"}, "allowed")
	hidden := f.save(t, f.admin, SaveInput{Kind: Machine, HostID: 902, Content: "priority hidden"}, "hidden")
	mixed := f.save(t, f.admin, SaveInput{Kind: Environment, RelatedHostIDs: []idgen.ID{901, 902}, Content: "priority mixed"}, "mixed")
	mixed, err := f.service.SetReaders(f.ctx, f.admin, mixed.ID, mixed.Version, []idgen.ID{f.alice.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, opt := range []ListOptions{
		{Hybrid: false}, {Hybrid: true}, {Query: "priority", Hybrid: true},
	} {
		opt.Scope = scope
		opt.Limit = 1
		seen := map[idgen.ID]bool{}
		for offset := 0; offset < 2; offset++ {
			opt.Offset = offset
			page, err := f.service.List(f.ctx, f.admin, opt)
			if err != nil || len(page.Items) != 1 || (offset == 0) != (page.NextOffset != nil) {
				t.Fatalf("unexpected page %#v: %v", page, err)
			}
			seen[page.Items[0].ID] = true
		}
		if !seen[plain.ID] || !seen[visible.ID] {
			t.Fatalf("hidden entries affected pagination: %v", seen)
		}
	}
	page, err := f.service.List(f.ctx, f.admin, ListOptions{Scope: testHosts{}, Hybrid: true, Query: "priority"})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != plain.ID {
		t.Fatalf("empty grant disclosed a host: %#v %v", page, err)
	}
	if _, err := f.service.List(f.ctx, f.admin, ListOptions{Scope: scope, HostID: 902}); !errors.Is(err, ErrDenied) {
		t.Fatal("explicit out-of-scope host", err)
	}
	both := testHosts{901: true, 902: true}
	page, err = f.service.List(f.ctx, f.alice, ListOptions{Scope: both, Hybrid: true, Query: "priority"})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != visible.ID {
		t.Fatalf("shared environment memory exceeded host ACLs: %#v %v", page, err)
	}
	if err := f.service.CheckScopedRefs(f.ctx, f.admin, []idgen.ID{hidden.ID}, nil, scope); !errors.Is(err, ErrDenied) {
		t.Fatal("hidden machine ref", err)
	}
	if err := f.service.CheckScopedRefs(f.ctx, f.alice, []idgen.ID{mixed.ID}, nil, both); !errors.Is(err, ErrDenied) {
		t.Fatal("ungranted related host", err)
	}
	if err := f.service.CheckScopedRefs(f.ctx, f.admin, []idgen.ID{visible.ID}, []idgen.ID{902}, scope); !errors.Is(err, ErrDenied) {
		t.Fatal("original hidden association", err)
	}
	// Internal readers retain the existing entry-level sharing policy.
	if err := f.service.CheckRefs(f.ctx, f.alice, []idgen.ID{mixed.ID}); err != nil {
		t.Fatal(err)
	}
}

func TestScopedMemorySemanticCandidates(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.Exec("CREATE SCHEMA test_vectors; CREATE EXTENSION vector WITH SCHEMA test_vectors"); err != nil {
		t.Skipf("pgvector unavailable: %v", err)
	}
	visible := f.save(t, f.admin, SaveInput{Kind: Machine, HostID: 901, Content: "allowed"}, "allowed")
	hidden := f.save(t, f.admin, SaveInput{Kind: Environment, RelatedHostIDs: []idgen.ID{901, 902}, Content: "restricted"}, "restricted")
	if _, err := f.db.Exec(`INSERT INTO system_settings(key,value,version,updated_by) VALUES($1,'{"enabled":true}',1,$2)`, systemsettings.MemoryEmbeddingKey, f.admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO memory_embedding_indexes(entry_id,entry_version,config_version,status,embedding,dimensions)
VALUES($1,1,1,'ready','[0,1]',2),($2,1,1,'ready','[1,0]',2)`, visible.ID, hidden.ID); err != nil {
		t.Fatal(err)
	}
	f.service.embeddingConfig = func(context.Context) (systemsettings.MemoryEmbeddingConfig, error) {
		return systemsettings.MemoryEmbeddingConfig{Version: 1, VectorSchema: "test_vectors"}, nil
	}
	f.service.embed = func(context.Context, systemsettings.MemoryEmbeddingConfig, string) (embedding, error) {
		return embedding{"[1,0]", 2}, nil
	}
	opt := ListOptions{Scope: testHosts{901: true}, Hybrid: true, Query: "natural language prompt", Limit: 1}
	page, err := f.service.List(f.ctx, f.admin, opt)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != visible.ID || page.Items[0].SearchMatch != "semantic" || page.NextOffset != nil {
		t.Fatalf("hidden vector affected ranking: %#v %v", page, err)
	}
}

type revokeOnAudit struct {
	Auditor
	revoked bool
}

func (a *revokeOnAudit) AuditEventInTx(ctx context.Context, tx *sql.Tx, actor, action, target string, detail auth.AuditDetail) error {
	a.revoked = true
	return a.Auditor.AuditEventInTx(ctx, tx, actor, action, target, detail)
}

func TestScopedMemoryWritesAndGrantRevocation(t *testing.T) {
	f := newFixture(t)
	scope := testHosts{901: true}
	check := func(context.Context) error { return nil }
	hidden := f.save(t, f.admin, SaveInput{Kind: Environment, RelatedHostIDs: []idgen.ID{901, 902}, Content: "restricted"}, "hidden")
	input := updateInput(hidden)
	input.RelatedHostIDs = []idgen.ID{901}
	source := MCPSource("512", scope, check)
	if _, err := f.service.Save(f.ctx, f.admin, input, source); !errors.Is(err, ErrDenied) {
		t.Fatalf("removed association bypassed scope: %v", err)
	}
	if _, err := f.service.Delete(f.ctx, f.admin, hidden.ID, hidden.Version, source); !errors.Is(err, ErrDenied) {
		t.Fatalf("deleted restricted entry: %v", err)
	}
	if _, err := f.service.Save(f.ctx, f.admin, SaveInput{Kind: Machine, HostID: 902, Content: "restricted"}, source); !errors.Is(err, ErrDenied) {
		t.Fatal("created restricted entry", err)
	}
	input = SaveInput{Kind: Personal, Content: "new personal", RelatedHostIDs: []idgen.ID{901}}
	result, err := f.service.Save(f.ctx, f.alice, input, source)
	if err != nil || !result.Changed || result.Entry.Source.Kind != "mcp" || result.Entry.Source.ToolCallID != "512" {
		t.Fatalf("direct attribution %#v %v", result, err)
	}
	replayed, err := f.service.Save(f.ctx, f.alice, input, source)
	if err != nil || !replayed.Replayed || replayed.Entry.ID != result.Entry.ID {
		t.Fatal("replay created another memory", err)
	}
	if _, err := f.service.Save(f.ctx, f.alice, input, MCPSource("512", testHosts{}, check)); !errors.Is(err, ErrDenied) {
		t.Fatal("receipt leaked to narrower scope", err)
	}
	if _, err := f.service.Save(f.ctx, f.alice, input, Source{Kind: "mcp", ToolCallID: "513"}); !errors.Is(err, ErrDenied) {
		t.Fatal("unverified MCP source", err)
	}
	auditor := &revokeOnAudit{Auditor: f.service.audit}
	f.service.audit = auditor
	revoked := MCPSource("514", scope, func(context.Context) error {
		if auditor.revoked {
			return ErrDenied
		}
		return nil
	})
	if _, err := f.service.Delete(f.ctx, f.alice, result.Entry.ID, result.Entry.Version, revoked); !errors.Is(err, ErrDenied) {
		t.Fatal("grant revoked before commit", err)
	}
	retained, err := f.service.Get(f.ctx, f.alice, result.Entry.ID)
	if err != nil || retained.DeletedAt != nil || retained.Version != result.Entry.Version {
		t.Fatal("revoked write was committed", err)
	}
	var leaked bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM memory_entry_versions WHERE tool_call_id='514')
OR EXISTS(SELECT 1 FROM memory_mutations WHERE request_key='mcp:514')`).Scan(&leaked); err != nil || leaked {
		t.Fatal("denial retained a write or receipt", err)
	}
}

func TestScopedMemorySearchRechecksRelatedHostAccess(t *testing.T) {
	f := newFixture(t)
	f.save(t, f.alice, SaveInput{Kind: Personal, Content: "priority restricted", RelatedHostIDs: []idgen.ID{901}}, "linked")
	f.save(t, f.alice, SaveInput{Kind: Personal, Content: "priority available"}, "unlinked")
	f.service.embeddingConfig = func(ctx context.Context) (systemsettings.MemoryEmbeddingConfig, error) {
		if _, err := f.db.ExecContext(ctx, "DELETE FROM host_grants WHERE user_id=$1", f.alice.ID); err != nil {
			t.Fatal(err)
		}
		return systemsettings.MemoryEmbeddingConfig{}, nil
	}
	page, err := f.service.List(f.ctx, f.alice, ListOptions{Scope: testHosts{901: true}, Hybrid: true, Query: "priority", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].Summary != "priority available" || page.NextOffset != nil {
		t.Fatalf("a revoked host affected the page during search: %#v %v", page, err)
	}
}
