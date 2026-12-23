package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
)

func TestV8MemoryToolsPreservePreviousCatalogs(t *testing.T) {
	previous := executionDefinitionsForVersion(7)
	current := executionDefinitionsForVersion(8)
	if aitools.MemoryVersion != 8 || len(current) != 24 || !reflect.DeepEqual(previous, current[:20]) {
		t.Fatal("V8 must append memory tools without rewriting V7")
	}
	for _, name := range []string{"memory_list", "memory_read", "memory_save", "memory_delete"} {
		for _, version := range []int{0, 2, 3, 4, 5, 6, 7, aitools.LatestExecutionVersion + 1} {
			if aitools.IsMemoryTool(version, name) {
				t.Fatalf("version %d accepted %s", version, name)
			}
			if _, ok := aitools.BackendAction(version, name); ok {
				t.Fatalf("version %d dispatched undeclared memory tool %s", version, name)
			}
		}
		if action, ok := aitools.BackendAction(8, name); !ok || action != name || aitools.IsExecutionTool(8, name) {
			t.Fatalf("%s must dispatch independently of Operation approvals", name)
		}
	}
	for _, name := range []string{"memory_grant", "memory_restore", "save_memory", ""} {
		if _, ok := aitools.BackendAction(8, name); ok {
			t.Fatalf("undeclared memory tool %s was accepted", name)
		}
	}
	legacy := executionSystemPromptForVersion(DefaultPrompt, 7)
	latest := executionSystemPromptForVersion(DefaultPrompt, 8)
	if strings.Contains(legacy, "memory_save") || !strings.Contains(legacy, "Every operation remains subject") {
		t.Fatal("V7 prompt changed")
	}
	for _, text := range []string{"memory_list", "memory_read", "memory_save", "memory_delete", "Decide yourself", "do not use the Shell/SQL three-mode approval system", "No memory tool can grant access", "expected_version"} {
		if !strings.Contains(latest, text) {
			t.Fatalf("V8 prompt missing %q", text)
		}
	}
	if strings.Contains(latest, "Every operation remains subject") {
		t.Fatal("V8 still applies remote execution approval to all tools")
	}
}

type memoryToolBackend struct {
	entry      memory.Entry
	page       memory.Page
	saved      memory.SaveInput
	source     memory.Source
	saveCalls  int
	saveError  error
	checkIDs   []idgen.ID
	checkError error
}

func (m *memoryToolBackend) List(context.Context, *auth.User, memory.ListOptions) (memory.Page, error) {
	return m.page, nil
}

func (m *memoryToolBackend) Get(_ context.Context, _ *auth.User, id idgen.ID) (memory.Entry, error) {
	if id != m.entry.ID {
		return memory.Entry{}, memory.ErrNotFound
	}
	return m.entry, nil
}

func (m *memoryToolBackend) Save(_ context.Context, _ *auth.User, input memory.SaveInput, source memory.Source) (memory.Mutation, error) {
	m.saved, m.source = input, source
	m.saveCalls++
	if m.saveError != nil {
		return memory.Mutation{}, m.saveError
	}
	return memory.Mutation{Entry: m.entry, Changed: true}, nil
}

func (m *memoryToolBackend) Delete(context.Context, *auth.User, idgen.ID, idgen.Long, memory.Source) (memory.Mutation, error) {
	return memory.Mutation{Entry: m.entry, Changed: true}, nil
}

func (m *memoryToolBackend) CheckRefs(_ context.Context, _ *auth.User, ids []idgen.ID) error {
	m.checkIDs = ids
	return m.checkError
}

func (m *memoryToolBackend) ChangesForTurn(context.Context, *auth.User, idgen.ID, idgen.ID) ([]memory.Change, error) {
	return nil, nil
}

func memoryToolRun(backend *memoryToolBackend) *Run {
	return &Run{ctx: context.Background(), service: &Service{memory: backend}, actor: &auth.User{ID: 10}, conversation: 20, turn: Turn{ID: 30}, toolVersion: 8}
}

func TestMemorySavePreservesOmittedDetailsAndBindsActualSource(t *testing.T) {
	host := idgen.ID(55)
	backend := &memoryToolBackend{entry: memory.Entry{ID: 41, Kind: "machine", Summary: "Original", Body: "Keep these details", FactType: "historical", HostID: &host, RelatedHostIDs: []idgen.ID{56}, Version: 7}}
	run := memoryToolRun(backend)
	outcome, err := run.executeMemoryTool(aitools.Call{Name: "memory_save", Arguments: json.RawMessage(`{"memory_id":"41","expected_version":"7","content":"Updated summary"}`)}, ToolView{ID: 90})
	if err != nil || outcome.Failed {
		t.Fatal("save failed", err)
	}
	if backend.saved.Content != "Updated summary" || backend.saved.FactType != "historical" || backend.saved.HostID != 55 || backend.saved.Kind != "machine" || !reflect.DeepEqual(backend.saved.RelatedHostIDs, []idgen.ID{56}) || backend.saved.Version != 7 {
		t.Fatalf("omitted details were lost: %#v", backend.saved)
	}
	if backend.source.Kind != "ai" || backend.source.ConversationID != 20 || backend.source.TurnID != 30 || backend.source.ToolCallID != "90" || backend.source.RequestID != "" {
		t.Fatalf("untrusted source binding: %#v", backend.source)
	}
	if !reflect.DeepEqual(outcome.Refs, []aitools.Ref{{Kind: "memory", ID: 41}}) {
		t.Fatal("memory content was not bound to its own authorization reference")
	}
	_, err = run.executeMemoryTool(aitools.Call{Name: "memory_save", Arguments: json.RawMessage(`{"memory_id":"41","expected_version":"7","content":"Updated summary","fact_type":"hypothesis","related_host_ids":[]}`)}, ToolView{ID: 91})
	if err != nil || backend.saved.FactType != "hypothesis" || len(backend.saved.RelatedHostIDs) != 0 {
		t.Fatal("explicit detail replacement did not apply", err)
	}
}

func TestMemoryArgumentsRejectInventedAuthorityAndMissingVersion(t *testing.T) {
	backend := &memoryToolBackend{entry: memory.Entry{ID: 41, Kind: "personal", Version: 1}}
	run := memoryToolRun(backend)
	for _, args := range []string{
		`{"kind":"personal","summary":"Legacy","body":"Extra"}`,
		`{"kind":"personal","content":"Entry","body":"Extra"}`,
		`{"kind":"personal","content":"Entry","owner_id":"99"}`,
		`{"kind":"environment","content":"Entry","readers":["99"]}`,
		`{"kind":"personal","content":"Entry","source":{"kind":"manual"}}`,
		`{"memory_id":"41","content":"Entry"}`,
		`{"memory_id":"041","expected_version":"1","content":"Entry"}`,
		`{"memory_id":"41","expected_version":"0","content":"Entry"}`,
		`{"kind":"personal","expected_version":"1","content":"Entry"}`,
	} {
		if _, err := run.executeMemoryTool(aitools.Call{Name: "memory_save", Arguments: json.RawMessage(args)}, ToolView{ID: 90}); !errors.Is(err, aitools.ErrInvalid) {
			t.Fatalf("invalid authority or version accepted: %s (%v)", args, err)
		}
	}
	if backend.saveCalls != 0 {
		t.Fatal("invalid memory arguments reached a mutation")
	}
	for _, args := range []string{`{"memory_id":"41"}`, `{"memory_id":"41","expected_version":"0"}`} {
		if _, err := run.executeMemoryTool(aitools.Call{Name: "memory_delete", Arguments: json.RawMessage(args)}, ToolView{ID: 91}); !errors.Is(err, aitools.ErrInvalid) {
			t.Fatal("delete accepted a missing current version")
		}
	}
}

func TestMemoryArgumentAllowanceRetainsBoundedEscapedBodies(t *testing.T) {
	var args struct {
		Body string `json:"body"`
	}
	body := strings.Repeat("\n", memory.MaxBody)
	raw, _ := json.Marshal(map[string]string{"body": body})
	if len(raw) <= 16*1024 || decodeMemoryArguments(raw, &args) != nil || args.Body != body {
		t.Fatal("valid escaped body did not survive bounded decoding")
	}
	for _, raw := range [][]byte{[]byte(`{} {}`), []byte(`{"unknown":true}`), []byte("{\"body\":\"\xff\"}"), []byte(strings.Repeat(" ", 128*1024) + "{}")} {
		if !errors.Is(decodeMemoryArguments(raw, &args), aitools.ErrInvalid) {
			t.Fatal("unbounded or invalid memory input accepted")
		}
	}
}

type memoryRefRegistry struct{ refs []aitools.Ref }

func (r *memoryRefRegistry) Check(_ context.Context, _ *auth.User, refs []aitools.Ref) error {
	r.refs = refs
	return nil
}

func (*memoryRefRegistry) Execute(context.Context, *auth.User, aitools.Call) (aitools.Outcome, error) {
	return aitools.Outcome{}, aitools.ErrInvalid
}

func TestMemoryReferencesUseTheirOwnAuthorization(t *testing.T) {
	backend := &memoryToolBackend{}
	registry := &memoryRefRegistry{}
	service := &Service{memory: backend, tools: registry}
	refs := []aitools.Ref{{Kind: "memory", ID: 17}, {Kind: "host", ID: 18}, {Kind: "memory", ID: 19}}
	if err := service.checkRefs(context.Background(), &auth.User{ID: 10}, refs); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(backend.checkIDs, []idgen.ID{17, 19}) || !reflect.DeepEqual(registry.refs, []aitools.Ref{{Kind: "host", ID: 18}}) {
		t.Fatal("memory and host permissions were conflated")
	}
	backend.checkError = memory.ErrDenied
	if !errors.Is(service.checkRefs(context.Background(), &auth.User{ID: 10}, refs), aitools.ErrContextRevoked) {
		t.Fatal("revoked memory was not protected")
	}
	backend.checkError = errors.New("database temporarily unavailable")
	if err := service.checkRefs(context.Background(), &auth.User{ID: 10}, refs); !errors.Is(err, backend.checkError) {
		t.Fatal("storage failure was incorrectly reported as revocation")
	}
}

func TestMemoryErrorsAreSpecificAndNeverLeakDiagnostics(t *testing.T) {
	for _, test := range []struct {
		err    error
		reason string
		stop   bool
	}{
		{memory.ErrConflict, "memory_version_conflict", false},
		{memory.ErrInvalid, "memory_invalid", false},
		{memory.ErrOutcomeUnknown, "memory_outcome_unknown", true},
	} {
		outcome := safeToolError(fmt.Errorf("password=must-not-leak: %w", test.err))
		var payload struct {
			Error struct {
				Message string `json:"message"`
				Reason  string `json:"reason_code"`
			} `json:"error"`
		}
		if json.Unmarshal(outcome.Data, &payload) != nil || !outcome.Failed || outcome.Stop != test.stop || payload.Error.Reason != test.reason || strings.Contains(payload.Error.Message, "must-not-leak") {
			t.Fatalf("unsafe or ambiguous memory error: %s", outcome.Data)
		}
	}
}

func TestMemoryContentListBudget(t *testing.T) {
	page := memory.Page{}
	for i := 1; i <= 50; i++ {
		page.Items = append(page.Items, memory.Entry{ID: idgen.ID(i), Summary: strings.Repeat("<", memory.MaxContent)})
	}
	out, err := memoryListOutcome(page, 3)
	var got memory.Page
	if err != nil || len(out.Data) > aitools.MaxResultBytes || json.Unmarshal(out.Data, &got) != nil || len(got.Items) == 0 || got.NextOffset == nil || *got.NextOffset != 3+len(got.Items) || len(out.Refs) != len(got.Items) {
		t.Fatal("list did not paginate by encoded size", err)
	}
	for _, item := range got.Items {
		if len(item.Content) != memory.MaxContent || item.ContentTruncated {
			t.Fatal("new memory was shortened")
		}
	}
	legacy := memory.Entry{ID: 51, Summary: "Old", Body: strings.Repeat("x", memory.MaxBody)}
	out, err = memoryListOutcome(memory.Page{Items: []memory.Entry{legacy}}, 0)
	if err != nil || json.Unmarshal(out.Data, &got) != nil || !got.Items[0].ContentTruncated || got.Items[0].Content != "Old" {
		t.Fatal("missing legacy detail marker", err)
	}
	run := memoryToolRun(&memoryToolBackend{entry: legacy})
	read, err := run.executeMemoryTool(aitools.Call{Name: "memory_read", Arguments: json.RawMessage(`{"memory_id":"51"}`)}, ToolView{})
	var entry memory.Entry
	if err != nil || json.Unmarshal(read.Data, &entry) != nil || entry.Content != "Old\n"+legacy.Body || entry.ContentTruncated {
		t.Fatal("memory_read did not recover legacy content", err)
	}
}
