package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/proto"
)

func TestAIToolsReadBoundaries(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(984)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, _ := audit.CreateUserWithRole(ctx, "tool-admin", "admin")
	owner, password, _ := audit.CreateUser(ctx, "tool-owner")
	other, _, _ := audit.CreateUser(ctx, "tool-other")
	_, token, err := audit.Authenticate(ctx, owner.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	inv := inventory.NewStore(db, ids)
	visible, hidden := ids.NewID(), ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'visible-host'),($2,'do-not-expose')", visible, hidden); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,false)", owner.ID, visible); err != nil {
		t.Fatal(err)
	}
	// Both tools must see an accepted sample before the minute flush, and
	// neither tool may serve it once the host grant is revoked below.
	if _, err := db.Exec("INSERT INTO agents(id,host_id,credential_hash) VALUES('tool-agent',$1,'fixture')", visible); err != nil {
		t.Fatal(err)
	}
	if err := inv.PrepareMetrics(ctx, "tool-agent", visible); err != nil {
		t.Fatal(err)
	}
	defer inv.ReleaseMetrics("tool-agent")
	details := &agentv1.HostDetails{TcpConnectionCount: proto.Uint32(0), UdpConnectionCount: proto.Uint32(13)}
	if err := inv.AcceptMetric("tool-agent", visible, inventory.Metric{Details: details}, time.Now()); err != nil {
		t.Fatal(err)
	}
	databases := dbworkspace.New(db, ids, vault, access, audit)
	registry := aitools.New(inv, access, databases, operation.NewReadService(access, audit, databases), time.Minute)
	service := aichat.New(db, ids, vault, access, audit).WithTools(registry)
	defer service.Close()
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	var selection atomic.Value
	selection.Store("normal")
	var requestCount atomic.Int32
	var loopRequests atomic.Int32
	waiting := make(chan struct{}, 2)
	resume := make(chan struct{})
	var mu sync.Mutex
	providerInputs := []string{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		var body struct {
			Input []map[string]json.RawMessage `json:"input"`
			Tools []any                        `json:"tools"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid request")
		}
		if len(body.Tools) != len(aitools.Definitions())+len(aitools.WebDefinitions()) {
			t.Error("tool schemas not declared")
		}
		encoded, _ := json.Marshal(body.Input)
		mu.Lock()
		providerInputs = append(providerInputs, string(encoded))
		mu.Unlock()
		if strings.Contains(string(encoded), "do-not-expose") {
			t.Error("unauthorized asset reached model")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var kind string
		json.Unmarshal(body.Input[len(body.Input)-1]["type"], &kind)
		mode := selection.Load().(string)
		if mode == "loop" && loopRequests.Add(-1) == 0 {
			mode = "normal"
		}
		if kind == "function_call_output" && mode != "loop" {
			if mode == "wait" {
				w.(http.Flusher).Flush()
				waiting <- struct{}{}
				select {
				case <-r.Context().Done():
					return
				case <-resume:
				}
			}
			fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"summary"}]}],"usage":{"input_tokens":100,"output_tokens":2}}}`+"\n\n")
			return
		}
		calls := []map[string]any{}
		add := func(name string, args string) {
			calls = append(calls, map[string]any{"type": "function_call", "call_id": fmt.Sprintf("call-%d-%d", requestCount.Load(), len(calls)), "name": name, "arguments": args})
		}
		switch mode {
		case "normal":
			add("list_assets", "{}")
			add("get_asset_metrics", fmt.Sprintf(`{"host_id":"%d"}`, visible))
			add("get_asset_metric_history", fmt.Sprintf(`{"host_id":"%d","minutes":5}`, visible))
		case "wait":
			add("list_assets", "{}")
		case "denied":
			add("get_asset_metrics", fmt.Sprintf(`{"host_id":"%d"}`, hidden))
		case "invalid":
			add("execute_shell", `{"command":"touch /tmp/not-allowed"}`)
		case "loop":
			add("list_assets", "{}")
		}
		if mode == "normal" {
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"先检查资产\"}\n\n")
			calls = append([]map[string]any{{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "先检查资产"}}}}, calls...)
		}
		event, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": calls, "usage": map[string]int{"input_tokens": 100, "output_tokens": 10}}})
		fmt.Fprintf(w, "data: %s\n\n", event)
	}))
	defer provider.Close()
	secret := "test-provider-key"
	model, err := service.SaveModel(ctx, admin, 0, aichat.ModelInput{Name: "tools", Protocol: "responses", BaseURL: provider.URL, Model: "test", MaxOutputTokens: 2048, CacheMode: "default", Enabled: true, APIKey: &secret})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, owner, model)
	if err != nil || conversation.ToolVersion != aitools.Version {
		t.Fatal("new conversation missing tool version", err)
	}
	run := func(conversation idgen.ID) aichat.Turn {
		t.Helper()
		requestCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		current, err := service.Start(requestCtx, owner, token, conversation, "inspect")
		if err != nil {
			t.Fatal(err)
		}
		return current.Execute(func(aichat.Event) error { return nil })
	}
	result := run(conversation.ID)
	if result.Status != "completed" || len(result.Tools) != 3 {
		t.Fatalf("tool round failed status=%s error=%s", result.Status, result.Error)
	}
	if len(result.Segments) != 5 || result.Segments[0].Type != "text" || result.Segments[0].Text != "先检查资产" || result.Segments[4].Type != "text" || result.Segments[4].Text != "summary" {
		t.Fatal("commentary/tool/final ordering lost", result.Segments)
	}
	for _, tool := range result.Tools {
		if tool.Status != "completed" {
			t.Fatal("read tool failed")
		}
		if strings.Contains(string(tool.Result), "do-not-expose") {
			t.Fatal("unauthorized asset exposed")
		}
	}
	history, err := service.Turns(ctx, owner, conversation.ID)
	if err != nil || len(history) != 1 || len(history[0].Tools) != 3 || len(history[0].Segments) != 5 {
		t.Fatal("tool history not durable", err)
	}
	if result.Usage.ModelDurationMS <= 0 || history[0].Usage.ModelDurationMS != result.Usage.ModelDurationMS {
		t.Fatal("provider timing did not survive database history")
	}
	if _, err := service.Turns(ctx, admin, conversation.ID); err == nil {
		t.Fatal("admin read another user's tool history")
	}
	if _, err := service.Turns(ctx, other, conversation.ID); err == nil {
		t.Fatal("other user read tool history")
	}
	mu.Lock()
	delivered := strings.Join(providerInputs, "\n")
	for _, field := range []string{"visible-host", "tcp_connection_count", "udp_connection_count", "tcp_connections", "udp_connections"} {
		if !strings.Contains(delivered, field) {
			t.Errorf("missing %s in model continuation", field)
		}
	}
	mu.Unlock()
	var encrypted []byte
	if err := db.QueryRow("SELECT encrypted_result FROM ai_tool_calls WHERE turn_id=$1 ORDER BY id LIMIT 1", result.ID).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encrypted), "visible-host") {
		t.Fatal("tool result stored plaintext")
	}
	selection.Store("denied")
	denied, _ := service.Create(ctx, owner, model)
	result = run(denied.ID)
	if result.Status != "completed" || len(result.Tools) != 1 || result.Tools[0].Status != "failed" || !strings.Contains(string(result.Tools[0].Result), "access_denied") {
		t.Fatal("unauthorized tool not returned as bounded error")
	}
	selection.Store("invalid")
	invalid, _ := service.Create(ctx, owner, model)
	result = run(invalid.ID)
	if result.Status != "completed" || result.Tools[0].Status != "failed" || !strings.Contains(string(result.Tools[0].Result), "invalid_arguments") {
		t.Fatal("undeclared execution tool accepted")
	}
	selection.Store("wait")
	stoppedConversation, _ := service.Create(ctx, owner, model)
	running, err := service.Start(ctx, owner, token, stoppedConversation.ID, "read then wait")
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan aichat.Turn, 1)
	go func() { stopped <- running.Execute(func(aichat.Event) error { return nil }) }()
	select {
	case <-waiting:
	case <-time.After(15 * time.Second):
		t.Fatal("tool continuation did not start")
	}
	if err := service.Stop(ctx, owner, stoppedConversation.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-stopped:
		if result.Status != "cancelled" || len(result.Tools) != 1 {
			t.Fatal("stop lost tool result or continued generation")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("stop did not cancel provider continuation")
	}
	selection.Store("loop")
	loopRequests.Store(20)
	loop, _ := service.Create(ctx, owner, model)
	before := requestCount.Load()
	result = run(loop.ID)
	if result.Status != "completed" || requestCount.Load()-before != 20 || len(result.Tools) != 19 {
		t.Fatal("valid continuation was stopped by a per-turn request count")
	}
	selection.Store("normal")
	// An audit outage prevents tool execution; it cannot be converted into a
	// successful tool outcome or hidden by the final model response.
	if _, err := db.Exec(`CREATE FUNCTION deny_tool_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='ai.tool.start' THEN RAISE EXCEPTION 'test audit unavailable'; END IF; RETURN NEW; END $$;
CREATE TRIGGER deny_tool_admission BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION deny_tool_admission()`); err != nil {
		t.Fatal(err)
	}
	auditFailure, _ := service.Create(ctx, owner, model)
	result = run(auditFailure.ID)
	if result.Status != "failed" || len(result.Tools) != 0 {
		t.Fatal("tool dispatched without admission audit")
	}
	if _, err := db.Exec("DROP TRIGGER deny_tool_admission ON audit_logs; DROP FUNCTION deny_tool_admission()"); err != nil {
		t.Fatal(err)
	}
	selection.Store("wait")
	revokedConversation, _ := service.Create(ctx, owner, model)
	running, err = service.Start(ctx, owner, token, revokedConversation.ID, "read before revoke")
	if err != nil {
		t.Fatal(err)
	}
	go func() { stopped <- running.Execute(func(aichat.Event) error { return nil }) }()
	select {
	case <-waiting:
	case <-time.After(15 * time.Second):
		t.Fatal("tool result continuation not reached")
	}
	if _, err := db.Exec("DELETE FROM host_grants WHERE user_id=$1", owner.ID); err != nil {
		t.Fatal(err)
	}
	close(resume)
	select {
	case completed := <-stopped:
		if completed.Status != "completed" || len(completed.Tools) != 1 || !strings.Contains(string(completed.Tools[0].Result), "visible-host") {
			t.Fatal("revocation erased an already delivered result", completed.Status)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("owner's turn did not finish")
	}
	if history, err := service.Turns(ctx, owner, conversation.ID); err != nil || len(history) != 1 || len(history[0].Tools) != 3 {
		t.Fatal("owner lost completed tool history", err)
	}
	selection.Store("normal")
	continued := run(conversation.ID)
	if continued.Status != "completed" || len(continued.Tools) != 3 {
		t.Fatal("owner could not continue after revocation", continued.Status, continued.Error)
	}
	for _, tool := range continued.Tools {
		if tool.Name == "list_assets" {
			if tool.Status != "completed" || strings.Contains(string(tool.Result), "visible-host") {
				t.Fatal("current asset listing retained revoked host", string(tool.Result))
			}
		} else if tool.Status != "failed" || !strings.Contains(string(tool.Result), "access_denied") {
			t.Fatal("new target read was not denied", tool.Name, string(tool.Result))
		}
	}
	// No Host grant implies database permission. Metadata uses its own gate.
	if _, err := registry.Execute(ctx, owner, aitools.Call{Name: "get_database_schema", Arguments: json.RawMessage(`{"database_id":"1","kind":"tables"}`)}); err == nil {
		t.Fatal("database metadata lacked independent permission")
	}
	// Real fixed metadata query against this isolated schema; defaults are
	// deliberately sensitive to verify the model allowlist removes them.
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil {
		t.Fatal("invalid test DB configuration")
	}
	var schema string
	if err := db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE tool_probe(id integer,payload text DEFAULT 'sensitive-default-sentinel')"); err != nil {
		t.Fatal(err)
	}
	databaseID, err := databases.Save(ctx, admin, 0, dbworkspace.Input{Name: "isolated-tool-db", Engine: "postgres", Address: cfg.Host, Port: int(cfg.Port), Database: cfg.Database, Username: cfg.User, Password: &cfg.Password, TLSMode: "require"})
	if err != nil {
		t.Fatal("failed to configure isolated metadata target")
	}
	if err := access.SetDatabaseGrants(ctx, admin, databaseID, []authz.DatabaseGrant{{UserID: owner.ID, Access: authz.DatabaseReadOnly}}); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"database_id": fmt.Sprint(databaseID), "kind": "columns", "schema": schema, "table": "tool_probe"})
	outcome, err := registry.Execute(ctx, owner, aitools.Call{Name: "get_database_schema", Arguments: args})
	if err != nil {
		t.Fatal("real fixed metadata query failed", err)
	}
	if !strings.Contains(string(outcome.Data), "payload") || strings.Contains(string(outcome.Data), "sensitive-default-sentinel") || strings.Contains(string(outcome.Data), "default") {
		t.Fatal("sensitive metadata not filtered")
	}
}
