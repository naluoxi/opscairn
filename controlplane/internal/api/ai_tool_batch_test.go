package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

type batchMetricGate struct {
	ready chan struct{}
	once  sync.Once
}

func (g *batchMetricGate) release() { g.once.Do(func() { close(g.ready) }) }

// Every outcome still comes from the actual authorized Registry. Gates hold its
// completed read at the return boundary so runtime slots remain occupied without
// timing sleeps, fake resource results, or changes to production code.
type batchReadRegistry struct {
	*aitools.Registry
	gates   map[string]*batchMetricGate
	started chan string
	mu      sync.Mutex
	active  int
	peak    int
	metrics int
}

func (r *batchReadRegistry) Execute(ctx context.Context, actor *auth.User, call aitools.Call) (aitools.Outcome, error) {
	if call.Name != "get_asset_metrics" {
		return r.Registry.Execute(ctx, actor, call)
	}
	r.mu.Lock()
	r.active++
	r.metrics++
	r.peak = max(r.peak, r.active)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}()
	outcome, err := r.Registry.Execute(ctx, actor, call)
	if err != nil {
		return outcome, err
	}
	if gate := r.gates[call.ID]; gate != nil {
		r.started <- call.ID
		select {
		case <-gate.ready:
		case <-ctx.Done():
			return aitools.Outcome{}, ctx.Err()
		}
	}
	return outcome, nil
}

func (r *batchReadRegistry) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.metrics, r.peak
}

type aiToolBatchFixture struct {
	service      *aichat.Service
	owner        *auth.User
	token        string
	conversation idgen.ID
	registry     *batchReadRegistry
	batches      [][]aitools.Call
	requests     atomic.Int32
}

func newAIToolBatchFixture(t *testing.T, version int, batchSizes []int, listFirst, gated bool) *aiToolBatchFixture {
	t.Helper()
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(985)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "batch-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner, password, err := audit.CreateUser(ctx, "batch-owner")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, owner.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	hosts := make([]idgen.ID, 5)
	for index := range hosts {
		hosts[index] = ids.NewID()
		if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,$2)", hosts[index], fmt.Sprintf("batch-host-%d", index)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,false)", owner.ID, hosts[index]); err != nil {
			t.Fatal(err)
		}
	}
	databases := dbworkspace.New(db, ids, vault, access, audit)
	t.Cleanup(databases.CloseTransactions)
	registry := &batchReadRegistry{
		Registry: aitools.New(inventory.NewStore(db, ids), access, databases, operation.NewReadService(access, audit, databases), time.Minute),
		gates:    map[string]*batchMetricGate{}, started: make(chan string, 32),
	}
	service := aichat.New(db, ids, vault, access, audit).WithTools(registry)
	if version >= 3 {
		executor := operation.NewExecutionService(db, ids, vault, access, audit, nil, nil, databases)
		t.Cleanup(executor.Close)
		service.WithExecution(executor)
	}
	t.Cleanup(service.Close)
	f := &aiToolBatchFixture{service: service, owner: owner, token: token, registry: registry}
	listName, metricsName := "list_assets", "get_asset_metrics"
	if version >= 4 {
		listName, metricsName = "asset_list", "asset_get_metrics"
	}
	if listFirst {
		f.batches = append(f.batches, []aitools.Call{{ID: "list-five", Name: listName, Arguments: json.RawMessage(`{}`)}})
	}
	for batchIndex, size := range batchSizes {
		calls := make([]aitools.Call, size)
		for index := range calls {
			arguments, _ := json.Marshal(map[string]string{"host_id": fmt.Sprint(hosts[index%len(hosts)])})
			calls[index] = aitools.Call{ID: fmt.Sprintf("metrics-%d-%d", batchIndex, index), Name: metricsName, Arguments: arguments}
			if gated {
				registry.gates[calls[index].ID] = &batchMetricGate{ready: make(chan struct{})}
			}
		}
		f.batches = append(f.batches, calls)
	}
	t.Cleanup(func() {
		for _, gate := range registry.gates {
			gate.release()
		}
	})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := int(f.requests.Add(1)) - 1
		var body struct {
			Input []struct {
				Type   string `json:"type"`
				CallID string `json:"call_id"`
				Output string `json:"output"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error("decode controlled provider request", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var expected []aitools.Call
		for _, batch := range f.batches[:min(step, len(f.batches))] {
			expected = append(expected, batch...)
		}
		var actual []struct{ id, output string }
		for _, item := range body.Input {
			if item.Type == "function_call_output" {
				actual = append(actual, struct{ id, output string }{item.CallID, item.Output})
			}
		}
		if len(actual) != len(expected) {
			t.Errorf("provider continuation received %d outputs, want %d", len(actual), len(expected))
		} else {
			for index, call := range expected {
				if actual[index].id != call.ID {
					t.Errorf("provider reordered/mispaired output %d: got %s want %s", index, actual[index].id, call.ID)
				}
				if call.Name == listName {
					var listed struct {
						Items []struct{ ID idgen.ID } `json:"items"`
					}
					if json.Unmarshal([]byte(actual[index].output), &listed) != nil || len(listed.Items) != len(hosts) {
						t.Errorf("real asset list did not return five authorized hosts: %s", actual[index].output)
					}
				} else {
					var arguments, result struct {
						HostID string `json:"host_id"`
					}
					if json.Unmarshal(call.Arguments, &arguments) != nil || json.Unmarshal([]byte(actual[index].output), &result) != nil || result.HostID != arguments.HostID {
						t.Errorf("output %s does not belong to its requested host: %s", call.ID, actual[index].output)
					}
				}
			}
		}
		var output []map[string]any
		if step < len(f.batches) {
			for _, call := range f.batches[step] {
				output = append(output, map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": string(call.Arguments)})
			}
		} else {
			output = []map[string]any{{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "batch complete"}}}}
		}
		event, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": output}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", event)
	}))
	t.Cleanup(provider.Close)
	model, err := service.SaveModel(ctx, admin, 0, aichat.ModelInput{
		Name: "controlled batch provider", Protocol: "responses", BaseURL: provider.URL,
		Model: "fixture", MaxOutputTokens: 2048, CacheMode: "default", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, owner, model)
	if err == nil && conversation.ToolVersion != version {
		_, err = db.Exec("UPDATE ai_conversations SET tool_version=$2 WHERE id=$1", conversation.ID, version)
		conversation.ToolVersion = version
	}
	if err != nil || conversation.ToolVersion != version {
		t.Fatal("create versioned batch conversation", conversation.ToolVersion, err)
	}
	f.conversation = conversation.ID
	return f
}

func (f *aiToolBatchFixture) start(t *testing.T) <-chan aichat.Turn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	t.Cleanup(cancel)
	run, err := f.service.Start(ctx, f.owner, f.token, f.conversation, "Inspect all five authorized assets.")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan aichat.Turn, 1)
	go func() { done <- run.Execute(func(aichat.Event) error { return nil }) }()
	return done
}

func waitBatchTurn(t *testing.T, done <-chan aichat.Turn) aichat.Turn {
	t.Helper()
	select {
	case turn := <-done:
		return turn
	case <-time.After(10 * time.Second):
		t.Fatal("batch turn did not finish")
		return aichat.Turn{}
	}
}

func waitBatchMetric(t *testing.T, f *aiToolBatchFixture, done <-chan aichat.Turn) string {
	t.Helper()
	select {
	case id := <-f.registry.started:
		return id
	case turn := <-done:
		t.Fatalf("batch ended before four reads occupied their slots: status=%s error=%s", turn.Status, turn.Error)
	case <-time.After(10 * time.Second):
		t.Fatal("real metric read did not reach its synchronization gate")
	}
	return ""
}

func TestAIToolBatchFiveAssetsPreservesPairingAndConcurrency(t *testing.T) {
	f := newAIToolBatchFixture(t, 4, []int{5}, true, true)
	done := f.start(t)
	first := make([]string, 4)
	for index := range first {
		first[index] = waitBatchMetric(t, f, done)
	}
	// Release a call other than the first model call, forcing completion order
	// to differ while the provider must still receive the original ID order.
	release := first[0]
	if release == "metrics-0-0" {
		release = first[1]
	}
	f.registry.gates[release].release()
	waitBatchMetric(t, f, done)
	for _, gate := range f.registry.gates {
		gate.release()
	}
	turn := waitBatchTurn(t, done)
	metrics, peak := f.registry.counts()
	if turn.Status != "completed" || strings.TrimSpace(turn.Output) != "batch complete" || len(turn.Tools) != 6 || metrics != 5 || peak != 4 || f.requests.Load() != 3 {
		t.Fatalf("five-asset batch failed: status=%s error=%s output=%q tools=%d metrics=%d peak=%d requests=%d", turn.Status, turn.Error, turn.Output, len(turn.Tools), metrics, peak, f.requests.Load())
	}
	for _, tool := range turn.Tools {
		if tool.Status != "completed" {
			t.Fatalf("real Registry tool did not complete: %+v", tool)
		}
	}
}

func TestAIToolBatchCancellationDoesNotStartQueuedFifthRead(t *testing.T) {
	f := newAIToolBatchFixture(t, 4, []int{5}, true, true)
	done := f.start(t)
	started := map[string]bool{}
	for range 4 {
		started[waitBatchMetric(t, f, done)] = true
	}
	if err := f.service.Stop(context.Background(), f.owner, f.conversation); err != nil {
		t.Fatal(err)
	}
	turn := waitBatchTurn(t, done)
	metrics, peak := f.registry.counts()
	if turn.Status != "cancelled" || turn.Phase != "stopped" || len(turn.Tools) != 5 || metrics != 4 || peak != 4 || f.requests.Load() != 2 {
		t.Fatalf("cancelled queue continued: status=%s metrics=%d peak=%d requests=%d", turn.Status, metrics, peak, f.requests.Load())
	}
	for _, tool := range turn.Tools {
		if tool.Name == "asset_get_metrics" && !started[tool.CallID] {
			t.Fatalf("queued fifth call entered tool admission after cancellation: %+v", tool)
		}
	}
}

func TestAIToolBatchHasNoPerTurnRequestOrCallLimit(t *testing.T) {
	for _, version := range []int{2, 3, 4, 5} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			sizes := make([]int, 20)
			for index := range sizes {
				sizes[index] = 2
			}
			f := newAIToolBatchFixture(t, version, sizes, false, false)
			turn := waitBatchTurn(t, f.start(t))
			metrics, peak := f.registry.counts()
			if turn.Status != "completed" || len(turn.Tools) != 40 || metrics != 40 || peak > 4 || f.requests.Load() != 21 {
				t.Fatalf("per-turn count stopped a valid chain: status=%s error=%s tools=%d metrics=%d peak=%d requests=%d", turn.Status, turn.Error, len(turn.Tools), metrics, peak, f.requests.Load())
			}
		})
	}
}

func TestAIStreamToolPhaseAndSnapshot(t *testing.T) {
	f := newAIToolBatchFixture(t, 4, []int{1}, false, false)
	ctx := context.Background()
	run, err := f.service.Start(ctx, f.owner, f.token, f.conversation, "Inspect a synthetic metric.")
	if err != nil {
		t.Fatal(err)
	}
	var phases []string
	turn := run.Execute(func(e aichat.Event) error {
		if e.TurnID == 0 || e.Phase == "" {
			t.Error("unbound stream event")
		}
		if len(phases) == 0 || phases[len(phases)-1] != e.Phase {
			phases = append(phases, e.Phase)
		}
		snapshot, err := f.service.Turns(ctx, f.owner, f.conversation)
		if err != nil {
			return err
		}
		if len(snapshot) != 1 || snapshot[0].ID != e.TurnID || snapshot[0].Phase != e.Phase {
			t.Errorf("snapshot out of sync at %s", e.Type)
		}
		return nil
	})
	if turn.Status != "completed" || strings.Join(phases, ",") != "waiting,tool,waiting,output,completed" {
		t.Fatalf("phase sequence %v, status %s", phases, turn.Status)
	}
}
