package operation

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

// This tests real PostgreSQL ledger boundaries, not an LLM or a remote shell.
func backgroundLedger(t *testing.T) *sql.DB {
	t.Helper()
	db := backgroundDatabase(t)
	if _, err := db.Exec(`CREATE TABLE execution_sessions(id bigint PRIMARY KEY,resource_kind text,resource_id bigint);
CREATE TABLE execution_operations(id bigint PRIMARY KEY,conversation_id bigint,execution_session_id bigint,action text,status text,encrypted_result bytea)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func backgroundDatabase(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated OPSCAIRN_TEST_DSN")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Host != "127.0.0.1" || config.Database != "opscairn_ci" {
		t.Fatal("background tests require the isolated loopback opscairn_ci database")
	}
	admin := stdlib.OpenDB(*config)
	name := "background_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE SCHEMA " + name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	config.RuntimeParams["search_path"] = name
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	return db
}

func backgroundJob() *shellExecutionJob {
	ctx, cancel := context.WithCancel(context.Background())
	return &shellExecutionJob{
		id: 41, actor: auth.User{ID: 9, Username: "background-test"}, token: "in-memory-test-token", conversation: 8,
		binding: executionBinding{ExecutionSessionView: ExecutionSessionView{ID: 21, Resource: ResourceRef{Kind: "host", ID: 7}}},
		request: ExecutionRequest{Description: "Read a status", Reason: "Check completion"},
		ctx:     ctx, cancel: cancel, done: make(chan struct{}), status: "running", active: true,
		result: execution.Result{ExitCode: -1, Stdout: "partial"},
	}
}

func TestExecutionBackgroundWaitOwnsLifetimeAndCompletion(t *testing.T) {
	db := backgroundLedger(t)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO execution_operations(id,status) VALUES(41,'running')"); err != nil {
		t.Fatal(err)
	}
	job := backgroundJob()
	defer job.cancel()
	service := &ExecutionService{db: db, vault: vault, jobs: map[idgen.ID]*shellExecutionJob{job.id: job}}
	toolCtx, cancelTool := context.WithCancel(context.Background())
	outcome, err := service.waitShellExecutionFor(toolCtx, job, time.Millisecond)
	cancelTool()
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		ID      idgen.ID         `json:"execution_id"`
		Running bool             `json:"running"`
		Result  execution.Result `json:"result"`
	}
	if json.Unmarshal(outcome.Data, &payload) != nil || payload.ID != job.id || !payload.Running || payload.Result.Stdout != "partial" {
		t.Fatalf("missing running identity/output: %s", outcome.Data)
	}
	if job.ctx.Err() != nil {
		t.Fatal("normal tool context completion cancelled the owned execution")
	}
	var ciphertext []byte
	if err := db.QueryRow("SELECT encrypted_result FROM execution_operations WHERE id=41").Scan(&ciphertext); err != nil || len(ciphertext) == 0 {
		t.Fatal("running snapshot was not persisted", err)
	}
	completed := make(chan BackgroundExecutionView, 2)
	service.WithCompletionHandler(func(actor *auth.User, token string, conversation idgen.ID, view BackgroundExecutionView) {
		if actor.ID != job.actor.ID || token != job.token || conversation != job.conversation {
			t.Error("completion identity changed")
		}
		completed <- view
	})
	job.mu.Lock()
	job.status, job.active = "completed", false
	job.payload = json.RawMessage(`{"execution_id":"41","running":false,"status":"completed","result":{"stdout":"done","outcome_known":true}}`)
	close(job.done)
	job.mu.Unlock()
	service.completeBackground(job)
	select {
	case view := <-completed:
		if view.ExecutionID != job.id || view.Status != "completed" || !strings.Contains(string(view.Result), "done") {
			t.Fatalf("completion lost its fact: %+v", view)
		}
	case <-time.After(time.Second):
		t.Fatal("completion was not delivered")
	}
	select {
	case <-completed:
		t.Fatal("duplicate completion")
	default:
	}
}

func TestExecutionCompletionRegistrationRace(t *testing.T) {
	for i := 0; i < 100; i++ {
		job := backgroundJob()
		job.background, job.active, job.status = true, false, "completed"
		service := &ExecutionService{jobs: map[idgen.ID]*shellExecutionJob{job.id: job}}
		delivered := make(chan BackgroundExecutionView, 2)
		var workers sync.WaitGroup
		workers.Add(2)
		go func() { defer workers.Done(); service.completeBackground(job) }()
		go func() {
			defer workers.Done()
			service.WithCompletionHandler(func(_ *auth.User, _ string, _ idgen.ID, view BackgroundExecutionView) { delivered <- view })
		}()
		workers.Wait()
		select {
		case <-delivered:
		case <-time.After(time.Second):
			t.Fatal("registration race dropped a completion")
		}
		select {
		case <-delivered:
			t.Fatal("registration race duplicated a completion")
		default:
		}
		job.cancel()
	}
}

func TestExecutionBackgroundCancelledWaiterDoesNotCancelJob(t *testing.T) {
	db := backgroundLedger(t)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO execution_operations(id,status) VALUES(41,'running')"); err != nil {
		t.Fatal(err)
	}
	job := backgroundJob()
	defer job.cancel()
	service := &ExecutionService{db: db, vault: vault, jobs: map[idgen.ID]*shellExecutionJob{job.id: job}}
	waiter, cancelWaiter := context.WithCancel(context.Background())
	cancelWaiter()
	if _, err := service.waitShellExecutionFor(waiter, job, time.Hour); err != context.Canceled {
		t.Fatalf("cancelled waiter returned %v", err)
	}
	if job.ctx.Err() != nil || !job.background || !job.active {
		t.Fatal("browser/turn cancellation killed the independent execution")
	}
}

func TestExecutionBackgroundStopSuppressesLateCompletion(t *testing.T) {
	db := backgroundDatabase(t)
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(978)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	actor, password, err := audit.CreateUser(context.Background(), "background-stop-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(context.Background(), actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key)
VALUES(1,'test','responses','http://127.0.0.1:1/v1','test','test',1,'default','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO ai_conversations(id,user_id,model_id,model_version,title) VALUES(8,$1,1,1,'background test')", actor.ID); err != nil {
		t.Fatal(err)
	}
	for _, pending := range []bool{false, true} {
		job := backgroundJob()
		job.actor, job.token, job.background = *actor, token, true
		service := &ExecutionService{db: db, vault: vault, audit: audit, jobs: map[idgen.ID]*shellExecutionJob{job.id: job}}
		if pending {
			job.active, job.status = false, "completed"
			service.completeBackground(job)
		}
		if err := service.CancelConversationExecutions(context.Background(), actor, token, 8); err != nil {
			t.Fatal(err)
		}
		// A new real user turn may reopen auto-resume, but it cannot revive this
		// stopped execution's completion notification.
		if _, err := db.Exec("UPDATE ai_conversations SET execution_auto_resume=true WHERE id=8"); err != nil {
			t.Fatal(err)
		}
		if !pending {
			job.active, job.status = false, "completed"
			service.completeBackground(job)
		}
		delivered := make(chan BackgroundExecutionView, 1)
		service.WithCompletionHandler(func(_ *auth.User, _ string, _ idgen.ID, view BackgroundExecutionView) { delivered <- view })
		select {
		case <-delivered:
			t.Fatal("Stop was undone by a later user turn")
		case <-time.After(20 * time.Millisecond):
		}
		job.cancel()
	}
}

func TestExecutionBackgroundOutputPreservesTextAndBoundsPreview(t *testing.T) {
	job := backgroundJob()
	defer job.cancel()
	job.result.Stdout = "TOKEN=fixture-page\n" + strings.Repeat("long output\n", 10000)
	view := job.snapshot()
	if len(view.Result) > 48*1024 || !strings.Contains(string(view.Result), "fixture-page") || !strings.Contains(string(view.Result), `"execution_id":"41"`) || !strings.Contains(string(view.Result), `"truncated":true`) {
		t.Fatalf("unsafe or unbounded output: bytes=%d", len(view.Result))
	}
}

func TestExecutionUnresolvedResourceBlocksReplacement(t *testing.T) {
	db := backgroundLedger(t)
	if _, err := db.Exec(`INSERT INTO execution_sessions VALUES(1,'host',7),(2,'host',7),(3,'host',8);
INSERT INTO execution_operations(id,conversation_id,execution_session_id,action,status) VALUES(41,8,1,'execute_shell','running')`); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"running", "unknown"} {
		if _, err := db.Exec("UPDATE execution_operations SET status=$1 WHERE id=41", status); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"open_execution_session", "execute_shell", "execute_sql", "begin_transaction"} {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			err = checkUnresolvedResource(context.Background(), tx, 8, action, ResourceRef{Kind: "host", ID: 7}, 0)
			tx.Rollback()
			if ExecutionErrorCode(err) != "execution_previous_unresolved" {
				t.Fatalf("%s %s allowed same-resource replacement: %v", status, action, err)
			}
		}
		for _, test := range []struct {
			action                          string
			conversation, resource, exclude idgen.ID
		}{
			{"execute_shell", 8, 8, 0}, {"execute_shell", 9, 7, 0}, {"get_execution_status", 8, 7, 0},
			{"close_execution_session", 8, 7, 0}, {"execute_shell", 8, 7, 41},
		} {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			err = checkUnresolvedResource(context.Background(), tx, test.conversation, test.action, ResourceRef{Kind: "host", ID: test.resource}, test.exclude)
			tx.Rollback()
			if err != nil {
				t.Fatalf("unrelated/read/own operation blocked: %+v %v", test, err)
			}
		}
	}
}
