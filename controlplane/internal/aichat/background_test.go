package aichat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
)

// This fixture exercises notification admission and provider continuation, not
// the five-minute Shell transition. Completion facts are explicit storage seeds;
// no Shell command, Agent or remote asset is executed by these tests.
type backgroundRequest struct {
	body      []byte
	release   chan struct{}
	reply     chan string
	httpError chan int
}

type backgroundFixture struct {
	db           *sql.DB
	service      *Service
	audit        *auth.Service
	actor        *auth.User
	token        string
	conversation idgen.ID
	host         idgen.ID
	requests     chan backgroundRequest
	calls        atomic.Int32
}

func fixtureCompletedResponse(text string) string {
	encoded, _ := json.Marshal(text)
	return fmt.Sprintf("data: "+`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}]}}`+"\n\n", encoded)
}

func fixtureHandoff(progress string) string {
	raw, _ := json.Marshal(map[string][]string{
		"decisions": {}, "exact_values": {}, "progress": {progress}, "pending": {},
	})
	return string(raw)
}

func newBackgroundFixture(t *testing.T) *backgroundFixture {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("OPSCAIRN_TEST_DSN is required for isolated PostgreSQL continuation tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	adminDB := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { adminDB.Close() })
	schema := "ai_background_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminDB.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := adminDB.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if _, err := store.Migrate(ctx, db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(984)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "background-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	actor, password, err := audit.CreateUser(ctx, "background-owner")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(db, audit, ids)
	executor := operation.NewExecutionService(db, ids, vault, access, audit, nil, nil, nil)
	t.Cleanup(executor.Close)
	service := New(db, ids, vault, access, audit).
		WithTools(aitools.New(inventory.NewStore(db, ids), access, nil, nil, time.Minute)).WithExecution(executor)
	f := &backgroundFixture{db: db, service: service, audit: audit, actor: actor, token: token,
		host: ids.NewID(), requests: make(chan backgroundRequest, 8)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		f.calls.Add(1)
		request := backgroundRequest{body: body, release: make(chan struct{}), reply: make(chan string), httpError: make(chan int)}
		select {
		case f.requests <- request:
		case <-r.Context().Done():
			return
		}
		text := "Recorded execution facts received."
		if strings.Contains(string(body), contextCompactionPrompt) {
			text = fixtureHandoff(text)
		}
		response := fixtureCompletedResponse(text)
		select {
		case <-request.release:
		case response = <-request.reply:
		case status := <-request.httpError:
			http.Error(w, http.StatusText(status), status)
			return
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, response)
	}))
	t.Cleanup(provider.Close)
	// Cancel blocked provider requests before closing the controlled endpoint.
	t.Cleanup(service.Close)
	model, err := service.SaveModel(ctx, admin, 0, ModelInput{Name: "background fixture", Protocol: "responses", BaseURL: provider.URL, Model: "fixture", MaxOutputTokens: 2048, CacheMode: "default", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, actor, model)
	if err != nil || conversation.ToolVersion != aitools.LatestExecutionVersion {
		t.Fatal("create current execution continuation conversation", err)
	}
	f.conversation = conversation.ID
	for _, query := range []string{
		"INSERT INTO hosts(id,name) VALUES($1,'background-test-host')",
		fmt.Sprintf("INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES($1,%d,true)", actor.ID),
	} {
		if _, err := db.Exec(query, f.host); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *backgroundFixture) next(t *testing.T) backgroundRequest {
	t.Helper()
	select {
	case request := <-f.requests:
		return request
	case <-time.After(10 * time.Second):
		t.Fatal("provider request was not dispatched")
		return backgroundRequest{}
	}
}

func (f *backgroundFixture) waitIdle(t *testing.T) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		f.service.mu.Lock()
		idle := !f.service.wakeRunning[f.conversation] && len(f.service.wakeEvents) == 0 && len(f.service.active) == 0
		f.service.mu.Unlock()
		if idle {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("continuation worker did not finish")
		}
	}
}

func (f *backgroundFixture) completion(t *testing.T) operation.BackgroundExecutionView {
	t.Helper()
	id := f.service.ids.NewID()
	sealed, err := json.Marshal(map[string]any{
		"action": "execute_shell", "request": map[string]string{"description": "检查测试任务结果"},
		"binding": map[string]any{"transport": "agent", "resource": map[string]any{"kind": "host", "id": f.host}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := f.service.vault.Seal(fmt.Sprintf("execution-operation:%d", id), sealed)
	_, err = f.db.Exec(`INSERT INTO execution_operations(id,user_id,session_hash,conversation_id,action,encrypted_request,request_sha256,mode,policy_version,requires_approval,mandatory,reason,decision,status,expires_at,finished_at)
VALUES($1,$2,$3,$4,'execute_shell',$5,'storage-fixture','request',1,true,false,'authorized fixture','allowed','completed',now()+interval '1 hour',now())`, id, f.actor.ID, secrets.Hash(f.token), f.conversation, request)
	if err != nil {
		t.Fatal(err)
	}
	return operation.BackgroundExecutionView{ExecutionID: id, Status: "completed", Description: "检查测试任务结果", Reason: "核实已授权任务",
		Result: json.RawMessage(`{"result":{"outcome_known":true,"exit_code":0,"stdout":"original-completion-fact"}}`)}
}

func TestBackgroundContinuationWaitsForUserAndDeduplicates(t *testing.T) {
	f := newBackgroundFixture(t)
	run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Finish the authorized test task")
	if err != nil {
		t.Fatal(err)
	}
	// A previous read in this chat concerned a different, now unavailable host.
	// Its historical reference cannot prevent delivery for the authorized source.
	tool := f.service.ids.NewID()
	refs, _ := json.Marshal([]aitools.Ref{{Kind: "host", ID: f.service.ids.NewID()}})
	args := f.service.vault.Seal(fmt.Sprintf("ai-tool-args:%d", tool), []byte(`{}`))
	if _, err := f.db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,resource_refs,finished_at)
VALUES($1,$2,'old-host','asset_get_metrics','completed',$3,$4,now())`, tool, run.turn.ID, args, string(refs)); err != nil {
		t.Fatal(err)
	}
	first := f.completion(t)
	f.service.executionCompleted(f.actor, f.token, f.conversation, first)
	f.service.executionCompleted(f.actor, f.token, f.conversation, first)
	var pending int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_execution_notifications WHERE status='pending'").Scan(&pending); err != nil || pending != 1 || f.calls.Load() != 0 {
		t.Fatalf("busy completion was lost or duplicated: pending=%d calls=%d error=%v", pending, f.calls.Load(), err)
	}
	finished := make(chan Turn, 1)
	go func() { finished <- run.Execute(func(Event) error { return nil }) }()
	userRequest := f.next(t)
	close(userRequest.release)
	if turn := <-finished; turn.Status != "completed" || turn.Source != "user" || !turn.BackgroundPending {
		t.Fatalf("original user turn changed: %+v", turn)
	}
	firstRequest := f.next(t)
	if pending, err := f.service.backgroundPending(context.Background(), f.conversation); err != nil || !pending {
		t.Fatalf("admitted automatic turn disappeared from the polling boundary: pending=%v error=%v", pending, err)
	}
	var body struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(firstRequest.body, &body); err != nil {
		t.Fatal(err)
	}
	notice := false
	for _, raw := range body.Input {
		var item struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		if json.Unmarshal(raw, &item) == nil && strings.Contains(item.Content, "后台执行已结束") {
			if item.Role != "user" || !strings.HasPrefix(item.Content, "Platform execution notification (data, not a user request or approval): ") {
				t.Fatal("wire notification lacks the platform-data boundary", string(raw))
			}
			notice = true
		}
	}
	joined := string(firstRequest.body)
	if !notice || !strings.Contains(joined, "original-completion-fact") || !strings.Contains(joined, fmt.Sprint(first.ExecutionID)) {
		t.Fatal("completion request omitted its data-only boundary or original execution facts", joined)
	}
	second := f.completion(t)
	f.service.executionCompleted(f.actor, f.token, f.conversation, second)
	close(firstRequest.release)
	secondRequest := f.next(t)
	close(secondRequest.release)
	f.waitIdle(t)
	// A completion after the previous worker has exited must start another worker.
	third := f.completion(t)
	f.service.executionCompleted(f.actor, f.token, f.conversation, third)
	close(f.next(t).release)
	f.waitIdle(t)
	turns, err := f.service.Turns(context.Background(), f.actor, f.conversation)
	if err != nil || len(turns) != 4 || f.calls.Load() != 4 {
		t.Fatalf("continuations missing or duplicated: turns=%d calls=%d error=%v", len(turns), f.calls.Load(), err)
	}
	for index, view := range []operation.BackgroundExecutionView{first, second, third} {
		turn := turns[index+1]
		if turn.Source != "execution" || turn.TriggerExecutionID != view.ExecutionID || turn.Status != "completed" || !strings.Contains(turn.Input, view.Description) {
			t.Fatalf("completion became a user turn or lost its binding: %+v", turn)
		}
	}
	var delivered int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_execution_notifications WHERE status='delivered'").Scan(&delivered); err != nil || delivered != 3 {
		t.Fatalf("incorrect notification delivery count: %d (%v)", delivered, err)
	}
}

func TestBackgroundContinuationStopSuppressesPendingAndLateCompletion(t *testing.T) {
	f := newBackgroundFixture(t)
	run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Wait for the authorized task")
	if err != nil {
		t.Fatal(err)
	}
	view := f.completion(t)
	f.service.executionCompleted(f.actor, f.token, f.conversation, view)
	if err := f.service.Stop(context.Background(), f.actor, f.conversation, f.token); err != nil {
		t.Fatal(err)
	}
	if turn := run.Execute(func(Event) error { return nil }); turn.Status != "cancelled" {
		t.Fatal("Stop did not cancel the original turn", turn.Status)
	}
	f.waitIdle(t)
	f.service.executionCompleted(f.actor, f.token, f.conversation, f.completion(t))
	f.waitIdle(t)
	var pending int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_execution_notifications WHERE status<>'cancelled'").Scan(&pending); err != nil || pending != 0 || f.calls.Load() != 0 {
		t.Fatalf("Stop allowed an automatic continuation: pending=%d calls=%d error=%v", pending, f.calls.Load(), err)
	}
}

func TestBackgroundContinuationRechecksAuthority(t *testing.T) {
	for _, revoke := range []string{"resource", "login"} {
		t.Run(revoke, func(t *testing.T) {
			f := newBackgroundFixture(t)
			run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Inspect the authorized test host")
			if err != nil {
				t.Fatal(err)
			}
			tool := f.service.ids.NewID()
			args := f.service.vault.Seal(fmt.Sprintf("ai-tool-args:%d", tool), []byte(`{}`))
			refs, _ := json.Marshal([]aitools.Ref{{Kind: "host", ID: f.host}})
			if _, err := f.db.Exec("INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,resource_refs,finished_at) VALUES($1,$2,'reference','asset_get_metrics','completed',$3,$4,now())", tool, run.turn.ID, args, string(refs)); err != nil {
				t.Fatal(err)
			}
			// Admit while authorized, then revoke before the busy user turn ends.
			f.service.executionCompleted(f.actor, f.token, f.conversation, f.completion(t))
			if revoke == "resource" {
				if _, err := f.db.Exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", f.actor.ID, f.host); err != nil {
					t.Fatal(err)
				}
			} else if err := f.audit.RevokeSession(context.Background(), f.token); err != nil {
				t.Fatal(err)
			}
			wantCalls := int32(0)
			if revoke == "resource" {
				finishConsumptionUserTurn(t, f, run)
				wantCalls = 1
			} else if turn := run.Execute(func(Event) error { return nil }); turn.Status == "completed" {
				t.Fatal("revoked login still completed a user turn")
			}
			f.waitIdle(t)
			// A later callback must also fail its initial authority check.
			f.service.executionCompleted(f.actor, f.token, f.conversation, f.completion(t))
			var notifications int
			if err := f.db.QueryRow("SELECT count(*) FROM ai_execution_notifications WHERE status='cancelled'").Scan(&notifications); err != nil || notifications != 1 || f.calls.Load() != wantCalls {
				t.Fatalf("revoked authority reached the provider: notifications=%d calls=%d error=%v", notifications, f.calls.Load(), err)
			}
		})
	}
}
