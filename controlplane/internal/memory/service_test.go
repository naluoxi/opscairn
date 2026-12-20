package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func memoryDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("memory validation requires isolated PostgreSQL")
		}
		t.Skip("no temporary PostgreSQL configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || cfg.Database != "opscairn_ci" {
		t.Fatal("memory tests require the isolated loopback opscairn_ci database")
	}
	admin := stdlib.OpenDB(*cfg)
	name := "opscairn_memory_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return db
}

type fixture struct {
	db                *sql.DB
	service           *Service
	admin, alice, bob *auth.User
	ctx               context.Context
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	db := memoryDB(t)
	if _, err := db.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES
(501,'memory-admin','unused','admin'),(502,'memory-alice','unused','user'),
(503,'memory-bob','unused','user'),(504,'memory-admin-two','unused','admin');
INSERT INTO hosts(id,name) VALUES(901,'memory-host-a'),(902,'memory-host-b');
INSERT INTO host_grants(user_id,host_id) VALUES(502,901)`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(87)
	if err != nil {
		t.Fatal(err)
	}
	auditor := auth.NewService(db, time.Hour, 4, ids)
	return fixture{db: db, service: New(db, ids, auditor), ctx: context.Background(),
		admin: &auth.User{ID: 501, Username: "memory-admin", Role: "admin", Enabled: true},
		alice: &auth.User{ID: 502, Username: "memory-alice", Role: "admin", Enabled: true},
		bob:   &auth.User{ID: 503, Username: "memory-bob", Role: "user", Enabled: true}}
}

func (f fixture) save(t *testing.T, actor *auth.User, input SaveInput, request string) Entry {
	t.Helper()
	result, err := f.service.Save(f.ctx, actor, input, Source{Kind: "manual", RequestID: request})
	if err != nil {
		t.Fatal(err)
	}
	return result.Entry
}

func updateInput(entry Entry) SaveInput {
	input := SaveInput{ID: entry.ID, Version: entry.Version, Kind: entry.Kind, Content: entry.Unified().Content, FactType: entry.FactType, RelatedHostIDs: entry.RelatedHostIDs}
	if entry.HostID != nil {
		input.HostID = *entry.HostID
	}
	return input
}

func TestValidationRejectsInvalidContent(t *testing.T) {
	valid := SaveInput{Kind: Personal, Content: "A single fact"}
	for _, change := range []func(*SaveInput){
		func(i *SaveInput) { i.Content = " \n\t" },
		func(i *SaveInput) { i.Content = strings.Repeat("x", MaxContent+1) },
		func(i *SaveInput) { i.Content = strings.Repeat("记", 683) },
		func(i *SaveInput) { i.Content = "before\x00after" },
		func(i *SaveInput) { i.Content = string([]byte{0xff}) },
		func(i *SaveInput) { i.ID = 1; i.Version = 0 },
		func(i *SaveInput) { i.FactType = "certain" },
		func(i *SaveInput) { i.RelatedHostIDs = []idgen.ID{1, 1} },
	} {
		input := valid
		change(&input)
		if _, err := validateSave(input); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid content accepted: %v", err)
		}
	}
	if got, err := validateSave(valid); err != nil || got.FactType != "fact" {
		t.Fatalf("simple memory must need no body: %#v %v", got, err)
	}
}

func TestCurrentAuthorizationAndPrivacy(t *testing.T) {
	f := newFixture(t)
	machine := f.save(t, f.admin, SaveInput{Kind: Machine, HostID: 901, Content: "machine summary\nconfig at /etc/example.conf"}, "machine")
	personal := f.save(t, f.alice, SaveInput{Kind: Personal, Content: "private preference\nprivate content must not enter audit", RelatedHostIDs: []idgen.ID{901}}, "personal")
	environment := f.save(t, f.admin, SaveInput{Kind: Environment, Content: "environment route", RelatedHostIDs: []idgen.ID{901, 902}}, "environment")
	if got, err := f.service.Get(f.ctx, f.alice, machine.ID); err != nil || got.CanWrite {
		t.Fatalf("view grant must provide read only: %#v %v", got, err)
	}
	for _, read := range []func() error{
		func() error { _, err := f.service.Get(f.ctx, f.admin, personal.ID); return err },
		func() error { _, err := f.service.Get(f.ctx, f.bob, personal.ID); return err },
		func() error { _, err := f.service.History(f.ctx, f.admin, personal.ID); return err },
		func() error { _, err := f.service.Get(f.ctx, f.alice, environment.ID); return err },
	} {
		if err := read(); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unexpected unauthorized read: %v", err)
		}
	}
	if _, err := f.service.Save(f.ctx, f.alice, updateInput(machine), Source{Kind: "manual"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("cached admin role must not authorize write: %v", err)
	}
	if _, err := f.service.SetReaders(f.ctx, f.alice, environment.ID, environment.Version, []idgen.ID{502}); !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrDenied) {
		t.Fatalf("ordinary actor must not share: %v", err)
	}
	environment, err := f.service.SetReaders(f.ctx, f.admin, environment.ID, environment.Version, []idgen.ID{502})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE user_id=502"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Get(f.ctx, f.alice, environment.ID); err != nil {
		t.Fatalf("explicit environment read must not require asset rights: %v", err)
	}
	if _, err := f.service.Get(f.ctx, f.alice, machine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked machine read survived: %v", err)
	}
	if err := f.service.CheckRefs(f.ctx, f.alice, []idgen.ID{machine.ID}); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked reference survived: %v", err)
	}
	if _, err := f.service.Get(f.ctx, f.alice, personal.ID); err != nil {
		t.Fatalf("personal association must remain private and readable to owner: %v", err)
	}
	if _, err := f.service.SetReaders(f.ctx, f.admin, environment.ID, environment.Version, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Get(f.ctx, f.alice, environment.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("environment revoke survived: %v", err)
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=502"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.List(f.ctx, f.alice, ListOptions{}); !errors.Is(err, ErrDenied) {
		t.Fatalf("disabled actor list survived: %v", err)
	}
	if _, err := f.service.Save(f.ctx, f.alice, SaveInput{Kind: Personal, Content: "disabled write"}, Source{Kind: "manual"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("disabled actor write survived: %v", err)
	}
	if _, err := f.db.Exec("UPDATE users SET role='user' WHERE id=501"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Save(f.ctx, f.admin, SaveInput{Kind: Machine, HostID: 901, Content: "demoted write"}, Source{Kind: "manual"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("demoted administrator retained write: %v", err)
	}
	var leaked bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_logs WHERE detail::text LIKE '%private content%' OR detail::text LIKE '%private preference%')`).Scan(&leaked); err != nil || leaked {
		t.Fatalf("ordinary audit leaked memory content: %v", err)
	}
}

func TestVersionsDeletionRestoreAndReceipts(t *testing.T) {
	f := newFixture(t)
	input := SaveInput{Kind: Personal, Content: "first body"}
	entry := f.save(t, f.alice, input, "create-once")
	replay, err := f.service.Save(f.ctx, f.alice, input, Source{Kind: "manual", RequestID: "create-once"})
	if err != nil || !replay.Replayed || replay.Entry.ID != entry.ID || replay.Entry.Version != 1 {
		t.Fatalf("create receipt not reused: %#v %v", replay, err)
	}
	changed := updateInput(entry)
	changed.Content = "second body"
	updated := f.save(t, f.alice, changed, "update-once")
	if updated.Version != 2 {
		t.Fatal("update did not advance revision")
	}
	if _, err := f.service.Save(f.ctx, f.alice, changed, Source{Kind: "manual"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale version accepted: %v", err)
	}
	deleted, err := f.service.Delete(f.ctx, f.alice, entry.ID, updated.Version, Source{Kind: "manual", RequestID: "delete-once"})
	if err != nil || deleted.Entry.DeletedAt == nil || deleted.Entry.Version != 3 {
		t.Fatalf("soft delete failed: %#v %v", deleted, err)
	}
	if err := f.service.CheckRefs(f.ctx, f.alice, []idgen.ID{entry.ID}); err != nil {
		t.Fatalf("soft deletion incorrectly revoked historical reference: %v", err)
	}
	page, err := f.service.List(f.ctx, f.alice, ListOptions{Kind: Personal})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("deleted memory remains in normal list: %#v %v", page, err)
	}
	page, err = f.service.List(f.ctx, f.alice, ListOptions{Kind: Personal, IncludeDeleted: true})
	if err != nil || len(page.Items) != 1 || page.Items[0].Summary != "second body" || page.Items[0].Body != "" {
		t.Fatalf("archive listing must return the stored content: %#v %v", page, err)
	}
	restored, err := f.service.Restore(f.ctx, f.alice, entry.ID, 3, 0, Source{Kind: "manual", RequestID: "undelete"})
	if err != nil || restored.Entry.DeletedAt != nil || restored.Entry.Version != 4 || restored.Entry.Summary != "second body" {
		t.Fatalf("undelete failed: %#v %v", restored, err)
	}
	reverted, err := f.service.Restore(f.ctx, f.alice, entry.ID, 4, 1, Source{Kind: "manual", RequestID: "restore-history"})
	if err != nil || reverted.Entry.Version != 5 || reverted.Entry.Summary != "first body" {
		t.Fatalf("history restore failed: %#v %v", reverted, err)
	}
	history, err := f.service.History(f.ctx, f.alice, entry.ID)
	if err != nil || len(history) != 5 || history[0].Version != 5 || history[4].Entry.Summary != "first body" {
		t.Fatalf("history was overwritten: %#v %v", history, err)
	}
	noop := updateInput(reverted.Entry)
	result, err := f.service.Save(f.ctx, f.alice, noop, Source{Kind: "manual", RequestID: "noop"})
	if err != nil || result.Changed || result.Entry.Version != 5 {
		t.Fatalf("noop manufactured a revision: %#v %v", result, err)
	}
	result, err = f.service.Save(f.ctx, f.alice, noop, Source{Kind: "manual", RequestID: "noop"})
	if err != nil || result.Changed || !result.Replayed {
		t.Fatalf("noop request lacked receipt: %#v %v", result, err)
	}
	noop.Content = "request substituted"
	if _, err := f.service.Save(f.ctx, f.alice, noop, Source{Kind: "manual", RequestID: "noop"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("request key accepted changed content: %v", err)
	}
	if _, err := f.service.Delete(f.ctx, f.alice, entry.ID, 5, Source{Kind: "manual", RequestID: "noop"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("request key accepted changed action: %v", err)
	}
}

func TestConcurrentVersionAndIdempotentCreate(t *testing.T) {
	f := newFixture(t)
	entry := f.save(t, f.alice, SaveInput{Kind: Personal, Content: "before"}, "initial")
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, text := range []string{"one", "two"} {
		go func(summary string) {
			<-start
			input := updateInput(entry)
			input.Content = summary
			_, err := f.service.Save(f.ctx, f.alice, input, Source{Kind: "manual"})
			results <- err
		}(text)
	}
	close(start)
	success, conflict := 0, 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			success++
		} else if errors.Is(err, ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("concurrent overwrite was not rejected: %d/%d", success, conflict)
	}
	var wg sync.WaitGroup
	created := make(chan Mutation, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := f.service.Save(f.ctx, f.alice, SaveInput{Kind: Personal, Content: "one request"}, Source{Kind: "manual", RequestID: "concurrent-create"})
			if err != nil {
				t.Error(err)
			}
			created <- result
		}()
	}
	wg.Wait()
	a, b := <-created, <-created
	if a.Entry.ID == 0 || a.Entry.ID != b.Entry.ID || a.Replayed == b.Replayed {
		t.Fatalf("duplicate concurrent create: %#v %#v", a, b)
	}
}

type unavailableAudit struct{}

func (unavailableAudit) AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error {
	return auth.ErrAuditUnavailable
}

func TestAuditFailureRollsBackBusinessAndReceipt(t *testing.T) {
	f := newFixture(t)
	f.service.audit = unavailableAudit{}
	if _, err := f.service.Save(f.ctx, f.alice, SaveInput{Kind: Personal, Content: "never committed"}, Source{Kind: "manual", RequestID: "audit-fail"}); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatalf("audit failure ignored: %v", err)
	}
	for _, table := range []string{"memory_entries", "memory_entry_versions", "memory_mutations"} {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("audit failure left %s facts: %d %v", table, count, err)
		}
	}
}

func (f fixture) aiSource(t *testing.T, call idgen.ID, name string) Source {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,
chat_token_limit,max_output_tokens,cache_mode,encrypted_key)
VALUES(701,'memory fixture','responses','https://example.test','fixture','fixture','max_completion_tokens',1024,'default','\x01') ON CONFLICT DO NOTHING;
INSERT INTO ai_conversations(id,user_id,model_id,model_version,title,tool_version)
VALUES(702,501,701,1,'memory fixture',8) ON CONFLICT DO NOTHING;
INSERT INTO ai_turns(id,conversation_id,user_id,input,status)
VALUES(704,702,501,'memory fixture','completed') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments)
VALUES($1,704,$2,$3,'running','\x01')`, call, "fixture-"+stringID(call), name); err != nil {
		t.Fatal(err)
	}
	return Source{Kind: "ai", ConversationID: 702, TurnID: 704, ToolCallID: stringID(call)}
}

func stringID(id idgen.ID) string {
	raw, _ := json.Marshal(id)
	return strings.Trim(string(raw), `"`)
}

func TestAIProvenanceReceiptsAndNetChanges(t *testing.T) {
	f := newFixture(t)
	initial := SaveInput{Kind: Environment, Content: "first route"}
	source := f.aiSource(t, 705, "memory_save")
	created, err := f.service.Save(f.ctx, f.admin, initial, source)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := f.service.Save(f.ctx, f.admin, initial, source)
	if err != nil || !replay.Replayed || replay.Entry.ID != created.Entry.ID {
		t.Fatalf("AI source replay created duplicate: %#v %v", replay, err)
	}
	updated := updateInput(created.Entry)
	updated.Content = "verified final route"
	if _, err := f.service.Save(f.ctx, f.admin, updated, f.aiSource(t, 706, "memory_save")); err != nil {
		t.Fatal(err)
	}
	temporary, err := f.service.Save(f.ctx, f.admin, SaveInput{Kind: Personal, Content: "temporary"}, f.aiSource(t, 707, "memory_save"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Delete(f.ctx, f.admin, temporary.Entry.ID, 1, f.aiSource(t, 708, "memory_delete")); err != nil {
		t.Fatal(err)
	}
	changes, err := f.service.ChangesForTurn(f.ctx, f.admin, 702, 704)
	if err != nil || len(changes) != 1 || changes[0].Action != "created" || changes[0].Before != nil ||
		changes[0].After.Summary != "verified final route" || changes[0].Version != 2 {
		t.Fatalf("turn changes must be net confirmed facts: %#v %v", changes, err)
	}
	if err := f.service.CheckRefs(f.ctx, f.admin, []idgen.ID{temporary.Entry.ID}); err != nil {
		t.Fatalf("deleted result invalidated same-round context: %v", err)
	}
	forged := source
	forged.TurnID = 705
	if _, err := f.service.Save(f.ctx, f.admin, initial, forged); !errors.Is(err, ErrDenied) {
		t.Fatalf("forged turn accepted: %v", err)
	}
	if _, err := f.service.Save(f.ctx, f.alice, initial, source); !errors.Is(err, ErrDenied) {
		t.Fatalf("forged owner accepted: %v", err)
	}
	if _, err := f.service.Save(f.ctx, f.admin, initial, Source{Kind: "manual", TurnID: 704}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("manual source accepted AI binding: %v", err)
	}
	if _, err := f.db.Exec("UPDATE users SET role='user' WHERE id=501"); err != nil {
		t.Fatal(err)
	}
	changes, err = f.service.ChangesForTurn(f.ctx, f.admin, 702, 704)
	if err != nil || len(changes) != 0 {
		t.Fatalf("revoked environment content leaked through history projection: %#v %v", changes, err)
	}
}

func TestTurnChangesPreserveInterleavedRevisionBoundaries(t *testing.T) {
	f := newFixture(t)
	entry := f.save(t, f.admin, SaveInput{Kind: Environment, Content: "original"}, "interleaved-create")
	input := updateInput(entry)
	input.Content = "first AI change"
	first, err := f.service.Save(f.ctx, f.admin, input, f.aiSource(t, 705, "memory_save"))
	if err != nil {
		t.Fatal(err)
	}
	input = updateInput(first.Entry)
	input.Content = "external manual change"
	external := f.save(t, f.admin, input, "interleaved-external")
	input = updateInput(external)
	input.Content = "original"
	last, err := f.service.Save(f.ctx, f.admin, input, f.aiSource(t, 706, "memory_save"))
	if err != nil {
		t.Fatal(err)
	}
	changes, err := f.service.ChangesForTurn(f.ctx, f.admin, 702, 704)
	if err != nil || len(changes) != 2 {
		t.Fatalf("interleaved writes must remain separate despite overall equal content: %#v %v", changes, err)
	}
	if changes[0].Version != 2 || changes[0].Before == nil || changes[0].Before.Summary != "original" || changes[0].After.Summary != "first AI change" ||
		changes[1].Version != last.Entry.Version || changes[1].Before == nil || changes[1].Before.Summary != "external manual change" || changes[1].After.Summary != "original" {
		t.Fatalf("turn claimed or cancelled an external revision: %#v", changes)
	}
	if changes[0].ID != changes[1].ID || changes[0].Version == changes[1].Version {
		t.Fatal("segments must retain one entry identity with distinct endpoint versions")
	}

	// Reversals are omitted only within an uninterrupted sequence of this
	// turn's own versions, not across another writer's intervening revision.
	unchanged := f.save(t, f.admin, SaveInput{Kind: Environment, Content: "same"}, "reversal-create")
	input = updateInput(unchanged)
	input.Content = "temporary AI content"
	forward, err := f.service.Save(f.ctx, f.admin, input, f.aiSource(t, 707, "memory_save"))
	if err != nil {
		t.Fatal(err)
	}
	input = updateInput(forward.Entry)
	input.Content = "same"
	if _, err := f.service.Save(f.ctx, f.admin, input, f.aiSource(t, 708, "memory_save")); err != nil {
		t.Fatal(err)
	}
	changes, err = f.service.ChangesForTurn(f.ctx, f.admin, 702, 704)
	if err != nil || len(changes) != 2 {
		t.Fatalf("uninterrupted net-zero change was shown: %#v %v", changes, err)
	}
	for _, change := range changes {
		if change.ID == unchanged.ID {
			t.Fatal("net-zero entry remained in turn changes")
		}
	}
}

func TestLegacyContentEditAndRestore(t *testing.T) {
	f := newFixture(t)
	entry := f.save(t, f.alice, SaveInput{Kind: Personal, Content: "Legacy"}, "create")
	body := strings.Repeat("旧", 4000) + "needle"
	if _, err := f.db.Exec("UPDATE memory_entries SET body=$1 WHERE id=$2", body, entry.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE memory_entry_versions SET snapshot=snapshot || jsonb_build_object('body',$1::text,'has_body',true) WHERE entry_id=$2`, body, entry.ID); err != nil {
		t.Fatal(err)
	}
	for _, hybrid := range []bool{false, true} {
		page, err := f.service.List(f.ctx, f.alice, ListOptions{Query: "needle", Hybrid: hybrid})
		if err != nil || len(page.Items) != 1 || page.Items[0].Unified().Content != "Legacy\n"+body {
			t.Fatalf("legacy search (hybrid=%t): %v", hybrid, err)
		}
	}
	edit := updateInput(entry)
	edit.Content = "Legacy\n" + body
	if _, err := f.service.Save(f.ctx, f.alice, edit, Source{Kind: "manual"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("oversized save should be rejected without truncation", err)
	}
	edit.Content = strings.Repeat("新", 682) + "ab"
	current := f.save(t, f.alice, edit, "replace")
	if current.Version != 2 || current.Body != "" || current.Summary != edit.Content {
		t.Fatal("single-field save left stale legacy content")
	}
	restored, err := f.service.Restore(f.ctx, f.alice, entry.ID, 2, 1, Source{Kind: "manual", RequestID: "restore"})
	if err != nil || restored.Entry.Unified().Content != "Legacy\n"+body || restored.Entry.Body != body {
		t.Fatal("legacy snapshot lost content", err)
	}
}
