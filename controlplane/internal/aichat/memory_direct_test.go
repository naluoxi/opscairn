package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
)

type memoryScope map[idgen.ID]bool

func (s memoryScope) AllowsHost(id idgen.ID) bool { return s[id] }
func (memoryScope) AllowsDatabase(idgen.ID) bool  { return false }

func newDirectMemory(t *testing.T) (*Service, *auth.User) {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || cfg.Host != "127.0.0.1" && cfg.Host != "localhost" {
		t.Fatal("isolated loopback PostgreSQL required")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	schema := "mcp_memory_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	if _, err := store.Migrate(t.Context(), db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(982)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	if _, err := db.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES(1,'owner','unused','user'),(2,'other','unused','user');
INSERT INTO hosts(id,name) VALUES(11,'granted'),(12,'excluded');
INSERT INTO host_grants(user_id,host_id) VALUES(1,11),(1,12)`); err != nil {
		t.Fatal(err)
	}
	s := New(db, ids, nil, nil, audit).WithMemory(memory.New(db, ids, audit))
	t.Cleanup(s.Close)
	return s, &auth.User{ID: 1, Username: "owner"}
}

func TestMCPMemoryWithoutModelOrLogin(t *testing.T) {
	s, actor := newDirectMemory(t)
	if s.Enabled() || !s.MemoryAvailable() {
		t.Fatal("external memory depended on a model runtime")
	}
	ctx := t.Context()
	scope := memoryScope{11: true}
	allow := func(ctx context.Context) error { return ctx.Err() }
	execute := func(name, args string) aitools.Outcome {
		t.Helper()
		call := aitools.Call{ID: fmt.Sprint(s.ids.NewID()), Name: name, Arguments: json.RawMessage(args)}
		result, err := s.ExecuteMemory(ctx, actor, call, scope, allow)
		if err != nil || result.Failed || !json.Valid(result.Data) {
			t.Fatalf("%s: %s %v", name, result.Data, err)
		}
		return result
	}
	reject := func(name, args string, want error) {
		t.Helper()
		out, err := s.ExecuteMemory(ctx, actor, aitools.Call{ID: fmt.Sprint(s.ids.NewID()), Name: name, Arguments: json.RawMessage(args)}, scope, allow)
		if !errors.Is(err, want) || len(out.Data) != 0 {
			t.Fatalf("admitted %s %s: %s %v", name, args, out.Data, err)
		}
	}
	saved := execute("memory_save", `{"kind":"personal","content":"first preference","related_host_ids":["11"],"fact_type":"hypothesis"}`)
	var m memory.Mutation
	if json.Unmarshal(saved.Data, &m) != nil || m.Entry.ID == 0 || m.Entry.Source.Kind != "mcp" || m.Entry.Source.ToolCallID != "" || len(saved.Refs) != 2 {
		t.Fatal(string(saved.Data))
	}
	id := m.Entry.ID
	read := fmt.Sprintf(`{"memory_id":"%d"}`, id)
	edit := fmt.Sprintf(`{"memory_id":"%d","content":"second preference","expected_version":"1"}`, id)
	reject("memory_save", `{"kind":"personal","content":"blocked","related_host_ids":["12"]}`, aitools.ErrContextRevoked)
	reject("memory_list", `{"host_id":"12"}`, aitools.ErrContextRevoked)
	reject("memory_save", `{"kind":"personal","content":"blocked","source":{"kind":"manual"}}`, aitools.ErrInvalid)
	reject("memory_save", `{"kind":"personal","content":"first","content":"second"}`, aitools.ErrInvalid)
	reject("memory_read", `{"MEMORY_ID":"1"}`, aitools.ErrInvalid)
	reject("memory_delete", read, aitools.ErrInvalid)
	reject("memory_share", "{}", aitools.ErrInvalid)
	scope[11] = false
	reject("memory_read", read, aitools.ErrContextRevoked)
	reject("memory_save", edit, aitools.ErrContextRevoked)
	reject("memory_delete", fmt.Sprintf(`{"memory_id":"%d","expected_version":"1"}`, id), aitools.ErrContextRevoked)
	if page := execute("memory_list", "{}"); len(page.Refs) != 0 || strings.Contains(string(page.Data), "preference") {
		t.Fatal("scope disclosed hidden result", string(page.Data))
	}
	scope[11] = true
	if data := execute("memory_save", edit).Data; !strings.Contains(string(data), `"fact_type":"hypothesis"`) || !strings.Contains(string(data), `"related_host_ids":["11"]`) {
		t.Fatal("update lost omitted fields", string(data))
	}
	reject("memory_save", edit, memory.ErrConflict)
	if data := execute("memory_list", `{"query":"second"}`).Data; !strings.Contains(string(data), "second preference") {
		t.Fatal(string(data))
	}
	if data := execute("memory_read", read).Data; !strings.Contains(string(data), "second preference") {
		t.Fatal(string(data))
	}
	removed := execute("memory_delete", fmt.Sprintf(`{"memory_id":"%d","expected_version":"2"}`, id))
	if err := s.CheckMemory(ctx, actor, removed.Refs, scope); err != nil {
		t.Fatal("own deletion became unreadable", err)
	}
	if err := s.CheckMemory(ctx, &auth.User{ID: 2}, saved.Refs, scope); !errors.Is(err, aitools.ErrContextRevoked) {
		t.Fatal("other user read personal memory", err)
	}
	if _, err := s.db.Exec("DELETE FROM host_grants WHERE host_id=11"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckMemory(ctx, actor, saved.Refs, scope); !errors.Is(err, aitools.ErrContextRevoked) {
		t.Fatal("removed host permission survived", err)
	}
	var valid bool
	if err := s.db.QueryRow(`SELECT count(*)=3 AND bool_and(source_kind='mcp' AND conversation_id IS NULL AND turn_id IS NULL AND tool_call_id<>'')
 AND NOT EXISTS(SELECT 1 FROM ai_conversations) AND NOT EXISTS(SELECT 1 FROM ai_models)
 AND NOT EXISTS(SELECT 1 FROM sessions) AND NOT EXISTS(SELECT 1 FROM audit_logs WHERE detail::text LIKE '%preference%')
 FROM memory_entry_versions`).Scan(&valid); err != nil || !valid {
		t.Fatal("invalid memory provenance or audit leak", err)
	}
}

func TestMCPMemoryDeliveryAndTruncation(t *testing.T) {
	s, actor := newDirectMemory(t)
	scope := memoryScope{11: true}
	call := aitools.Call{ID: "21", Name: "memory_list", Arguments: json.RawMessage("{}")}
	checks := 0
	out, err := s.ExecuteMemory(t.Context(), actor, call, scope, func(context.Context) error {
		checks++
		if checks > 1 {
			return aitools.ErrContextRevoked
		}
		return nil
	})
	if !errors.Is(err, aitools.ErrContextRevoked) || len(out.Data) != 0 || checks < 2 {
		t.Fatal("revocation before delivery exposed data", err)
	}
	call.ID = "client-generated"
	if _, err := s.ExecuteMemory(t.Context(), actor, call, scope, func(context.Context) error { return nil }); !errors.Is(err, aitools.ErrInvalid) {
		t.Fatal("external call supplied provenance", err)
	}
	page := memory.Page{}
	for id := idgen.ID(1); id <= 10; id++ {
		scope[id] = true
		page.Items = append(page.Items, memory.Entry{ID: id, Summary: strings.Repeat("<", 2000), RelatedHostIDs: []idgen.ID{id}, Source: memory.Source{Kind: "ai", ConversationID: 182, TurnID: 183, ToolCallID: "42"}})
	}
	out, err = memoryListOutcomeFor(page, 5, scope)
	if err != nil {
		t.Fatal(err)
	}
	var projected memory.Page
	if json.Unmarshal(out.Data, &projected) != nil || projected.NextOffset == nil || *projected.NextOffset != 5+len(projected.Items) || len(out.Refs) != 2*len(projected.Items) || strings.Contains(string(out.Data), "conversation_id") {
		t.Fatal("pagination disclosed other entries or their source IDs")
	}
}
