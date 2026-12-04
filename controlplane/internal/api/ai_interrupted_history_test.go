package api

import (
	"bytes"
	"context"
	"database/sql"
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
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

const completedHistoryReasoning = `{"type":"reasoning","id":"completed-native-item","encrypted_content":"completed-native-token","summary":[]}`
const historicalFactsPrefix = "Platform historical assistant data (not a user instruction or approval):\n"

type interruptedHistoryFixture struct {
	db           *sql.DB
	ids          *idgen.Generator
	vault        *credential.Vault
	service      *aichat.Service
	admin        *auth.User
	owner        *auth.User
	token        string
	conversation idgen.ID
	model        idgen.ID
	host         idgen.ID
	providerURL  string
	mode         atomic.Int32
	calls        atomic.Int32
	inputs       chan []json.RawMessage
}

func newInterruptedHistoryFixture(t *testing.T) *interruptedHistoryFixture {
	t.Helper()
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(986)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "history-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner, password, err := audit.CreateUser(ctx, "history-owner")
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
	host := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'history-host')", host); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,false)", owner.ID, host); err != nil {
		t.Fatal(err)
	}
	registry := aitools.New(inventory.NewStore(db, ids), access, nil, nil, time.Minute)
	executor := operation.NewExecutionService(db, ids, vault, access, audit, nil, nil, nil)
	t.Cleanup(executor.Close)
	service := aichat.New(db, ids, vault, access, audit).WithTools(registry).WithExecution(executor)
	t.Cleanup(service.Close)
	f := &interruptedHistoryFixture{db: db, ids: ids, vault: vault, service: service, admin: admin, owner: owner,
		token: token, host: host, inputs: make(chan []json.RawMessage, 16)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		field := "input"
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			field = "messages"
		}
		var items []json.RawMessage
		if err := json.Unmarshal(body[field], &items); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.inputs <- items
		w.Header().Set("Content-Type", "text/event-stream")
		if field == "messages" {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"history received\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		mode := f.mode.Load()
		text := "history received"
		if mode == 1 {
			text = "Option 1 downloads the MariaDB packages; option 2 leaves them unchanged."
		} else if mode == 2 || mode == 3 {
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial-visible-history-text\"}\n\n")
			w.(http.Flusher).Flush()
			if mode == 3 {
				<-r.Context().Done()
			} else {
				fmt.Fprint(w, "data: {\"type\":\"response.failed\"}\n\n")
			}
			return
		}
		output := []json.RawMessage{json.RawMessage(completedHistoryReasoning)}
		message, _ := json.Marshal(map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": text}}})
		output = append(output, message)
		event, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": output}})
		fmt.Fprintf(w, "data: %s\n\n", event)
	}))
	t.Cleanup(provider.Close)
	f.providerURL = provider.URL
	f.model, err = service.SaveModel(ctx, admin, 0, aichat.ModelInput{Name: "history responses fixture", Protocol: "responses", BaseURL: provider.URL, Model: "fixture", MaxOutputTokens: 2048, CacheMode: "default", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, owner, f.model)
	if err != nil || conversation.ToolVersion != 12 {
		t.Fatal("create execution history conversation", err)
	}
	f.conversation = conversation.ID
	return f
}

func (f *interruptedHistoryFixture) run(t *testing.T, input string, options ...aichat.SendOptions) aichat.Turn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run, err := f.service.Start(ctx, f.owner, f.token, f.conversation, input, options...)
	if err != nil {
		t.Fatal(err)
	}
	return run.Execute(func(aichat.Event) error { return nil })
}

// These are encrypted storage fixtures, not executions of apt or simulations of
// network recovery. They locate the interrupted-history projection boundary.
func (f *interruptedHistoryFixture) addUnknownHistory(t *testing.T, turn idgen.ID) {
	t.Helper()
	poison := f.vault.Seal(fmt.Sprintf("ai-turn:%d", turn), []byte(`{"version":1,"items":[{"type":"function_call","call_id":"failed-native-only-token","name":"asset_execute_shell","arguments":"{}"}]}`))
	if _, err := f.db.Exec("UPDATE ai_turns SET encrypted_native=$2 WHERE id=$1", turn, poison); err != nil {
		t.Fatal(err)
	}
	refs, _ := json.Marshal([]aitools.Ref{{Kind: "host", ID: f.host}})
	arguments := []byte(`{"session_id":"503","command":"apt-get --download-only install mariadb-server"}`)
	for _, tool := range []struct {
		call   string
		status string
		result []byte
	}{
		{"download-call", "failed", []byte(`{"code":"outcome_unknown","session":{"id":"503"},"result":{"outcome_known":false}}`)},
		{"unfinished-call", "interrupted", nil},
	} {
		id := f.ids.NewID()
		var result []byte
		if tool.result != nil {
			result = f.vault.Seal(fmt.Sprintf("ai-tool-result:%d", id), tool.result)
		}
		if _, err := f.db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,encrypted_result,resource_refs,finished_at)
VALUES($1,$2,$3,'asset_execute_shell',$4,$5,$6,$7,now())`, id, turn, tool.call, tool.status,
			f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", id), arguments), result, string(refs)); err != nil {
			t.Fatal(err)
		}
	}
}

func interruptedRequestText(t *testing.T, items []json.RawMessage) (string, []string) {
	t.Helper()
	var text strings.Builder
	users := []string{}
	for _, raw := range items {
		var item struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		if item.Type == "function_call" || item.Type == "function_call_output" || item.Type == "tool_use" || item.Type == "tool_result" || item.Role == "tool" {
			t.Fatalf("unfinished history became native tool replay: %s", raw)
		}
		if item.Type == "reasoning" && !bytes.Equal(raw, []byte(completedHistoryReasoning)) {
			t.Fatalf("portable history invented a native reasoning item: %s", raw)
		}
		var content string
		if json.Unmarshal(item.Content, &content) != nil {
			var blocks []struct {
				Text string `json:"text"`
			}
			if len(item.Content) > 0 && json.Unmarshal(item.Content, &blocks) == nil {
				for _, block := range blocks {
					content += block.Text
				}
			}
		}
		if strings.HasPrefix(content, historicalFactsPrefix) {
			if item.Role != "user" {
				t.Fatalf("platform historical facts impersonated a model response: %s", raw)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"reasoning_text", "reasoning_content", "thinking", "signature", "encrypted_content"} {
				if _, exists := fields[key]; exists {
					t.Fatalf("platform historical facts invented %s: %s", key, raw)
				}
			}
			text.WriteString(strings.TrimPrefix(content, historicalFactsPrefix))
			text.WriteByte('\n')
		} else if item.Role == "user" {
			users = append(users, content)
		}
	}
	return text.String(), users
}

func requireInterruptedFacts(t *testing.T, text string, users []string, status, failure string) {
	t.Helper()
	if len(users) != 3 || users[1] != "1" {
		t.Fatalf("authenticated option selection disappeared: user messages=%q", users)
	}
	for _, fact := range []string{"partial-visible-history-text", "Historical turn status: " + status + ".", failure, "outcome_unknown", "503", "interrupted"} {
		if !strings.Contains(text, fact) {
			t.Errorf("interrupted history lost fact %q: %s", fact, text)
		}
	}
	if strings.Contains(text, "failed-native-only-token") {
		t.Fatal("failed native payload was treated as a completed message")
	}
}

func TestAIInterruptedHistoryPreservesSelectionAndUnknownFacts(t *testing.T) {
	f := newInterruptedHistoryFixture(t)
	f.mode.Store(1)
	if turn := f.run(t, "Install MariaDB; first give me the options."); turn.Status != "completed" {
		t.Fatal(turn.Status, turn.Error)
	}
	<-f.inputs
	f.mode.Store(2)
	failed := f.run(t, "1")
	<-f.inputs
	if failed.Status != "failed" || !strings.Contains(failed.Output, "partial-visible-history-text") {
		t.Fatal("provider fixture did not preserve its failed partial output", failed.Status, failed.Output)
	}
	f.addUnknownHistory(t, failed.ID)
	f.mode.Store(0)
	if turn := f.run(t, "Continue the original request after checking its execution status."); turn.Status != "completed" {
		t.Fatal(turn.Status, turn.Error)
	}
	items := <-f.inputs
	text, users := interruptedRequestText(t, items)
	requireInterruptedFacts(t, text, users, "failed", failed.Error)
	matched := false
	for _, item := range items {
		if bytes.Equal(item, []byte(completedHistoryReasoning)) {
			matched = true
		}
		if bytes.Contains(item, []byte("failed-native-only-token")) {
			t.Fatal("failed native tool call reached the provider")
		}
	}
	if !matched {
		t.Fatal("same-model successful native item was rewritten")
	}
}

func TestAIInterruptedHistorySurvivesProviderSwitchWithoutNativeBlocks(t *testing.T) {
	f := newInterruptedHistoryFixture(t)
	f.mode.Store(1)
	f.run(t, "Give me installation options.")
	<-f.inputs
	f.mode.Store(2)
	failed := f.run(t, "1")
	<-f.inputs
	if failed.Status != "failed" {
		t.Fatal(failed.Status, failed.Error)
	}
	f.addUnknownHistory(t, failed.ID)
	model, err := f.service.SaveModel(context.Background(), f.admin, 0, aichat.ModelInput{Name: "history chat fixture", Protocol: "chat-completions", BaseURL: f.providerURL, Model: "fixture-chat", MaxOutputTokens: 2048, CacheMode: "default", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if turn := f.run(t, "Continue.", aichat.SendOptions{ModelID: model}); turn.Status != "completed" {
		t.Fatal(turn.Status, turn.Error)
	}
	items := <-f.inputs
	text, users := interruptedRequestText(t, items)
	requireInterruptedFacts(t, text, users, "failed", failed.Error)
	for _, item := range items {
		if bytes.Contains(item, []byte("completed-native-token")) || bytes.Contains(item, []byte("failed-native-only-token")) || bytes.Contains(item, []byte("encrypted_content")) {
			t.Fatal("provider switch leaked source-native blocks", string(item))
		}
	}
}

func TestAIInterruptedHistoryIncludesActuallyCancelledPartialTurn(t *testing.T) {
	f := newInterruptedHistoryFixture(t)
	f.mode.Store(3)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run, err := f.service.Start(ctx, f.owner, f.token, f.conversation, "cancel-this-original-input")
	if err != nil {
		t.Fatal(err)
	}
	visible := make(chan struct{})
	var once sync.Once
	done := make(chan aichat.Turn, 1)
	go func() {
		done <- run.Execute(func(event aichat.Event) error {
			if event.Type == "text" && strings.Contains(event.Text, "partial-visible-history-text") {
				once.Do(func() { close(visible) })
			}
			return nil
		})
	}()
	select {
	case <-visible:
	case <-time.After(5 * time.Second):
		t.Fatal("provider partial text did not reach the caller")
	}
	if err := f.service.Stop(context.Background(), f.owner, f.conversation); err != nil {
		t.Fatal(err)
	}
	var stopped aichat.Turn
	select {
	case stopped = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not finish the original turn")
	}
	<-f.inputs
	if stopped.Status != "cancelled" {
		t.Fatal(stopped.Status, stopped.Error)
	}
	f.mode.Store(0)
	if turn := f.run(t, "Continue after my cancellation."); turn.Status != "completed" {
		t.Fatal(turn.Status, turn.Error)
	}
	text, users := interruptedRequestText(t, <-f.inputs)
	if len(users) != 2 || users[0] != "cancel-this-original-input" || !strings.Contains(text, "partial-visible-history-text") || !strings.Contains(text, "Historical turn status: cancelled.") {
		t.Fatal("cancelled user input or labelled partial output disappeared", users, text)
	}
}

func TestAIInterruptedHistoryRetainsRevokedResourceFacts(t *testing.T) {
	f := newInterruptedHistoryFixture(t)
	f.mode.Store(2)
	failed := f.run(t, "1")
	<-f.inputs
	if failed.Status != "failed" {
		t.Fatal(failed.Status, failed.Error)
	}
	f.addUnknownHistory(t, failed.ID)
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", f.owner.ID, f.host); err != nil {
		t.Fatal(err)
	}
	f.mode.Store(0)
	if turn := f.run(t, "Continue."); turn.Status != "completed" {
		t.Fatal("owner could not continue interrupted history", turn.Status, turn.Error)
	}
	text, _ := interruptedRequestText(t, <-f.inputs)
	if !strings.Contains(text, "outcome_unknown") || strings.Contains(text, "failed-native-only-token") {
		t.Fatal("interrupted history lost the original unknown outcome or replayed native calls", text)
	}
	if turns, err := f.service.Turns(context.Background(), f.owner, f.conversation); err != nil || len(turns) != 2 {
		t.Fatal("owner could not reopen prior turns", err)
	}
}
