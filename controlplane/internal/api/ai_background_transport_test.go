package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

// This is a real authenticated API and PostgreSQL lifecycle regression. The
// gated provider is deterministic transport coverage, not a vendor-model test.
type aiBackgroundTransportFixture struct {
	server            *httptest.Server
	token             string
	outsider          string
	otherConversation idgen.ID
	host              idgen.ID
	revokeAccess      func()
	conversation      idgen.ID
	release           chan struct{}
	releaseOnce       sync.Once
	cancelled         chan struct{}
	requests          atomic.Int32
}

func newAIBackgroundTransportFixture(t *testing.T) *aiBackgroundTransportFixture {
	t.Helper()
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(987)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, adminPassword, err := audit.CreateUserWithRole(ctx, "transport-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner, password, err := audit.CreateUser(ctx, "transport-owner")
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
	inv := inventory.NewStore(db, ids)
	host := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'transport-host')", host); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,false)", owner.ID, host); err != nil {
		t.Fatal(err)
	}
	service := aichat.New(db, ids, vault, access, audit).WithTools(aitools.New(inv, access, nil, nil, time.Minute))
	f := &aiBackgroundTransportFixture{token: token, host: host, release: make(chan struct{}), cancelled: make(chan struct{}, 1)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := f.requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if call == 1 {
			fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"transport-list","name":"list_assets","arguments":"{}","status":"completed"}]}}`+"\n\n")
			return
		}
		fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"transport partial"}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-f.release:
			fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"transport partial complete"}]}],"usage":{"input_tokens":100,"output_tokens":5}}}`+"\n\n")
		case <-r.Context().Done():
			f.cancelled <- struct{}{}
		}
	}))
	model, err := service.SaveModel(ctx, admin, 0, aichat.ModelInput{Name: "transport fixture", Protocol: "responses", BaseURL: provider.URL,
		Model: "fixture", MaxOutputTokens: 2048, CacheMode: "default", Enabled: true})
	if err != nil {
		provider.Close()
		service.Close()
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, owner, model)
	if err != nil {
		provider.Close()
		service.Close()
		t.Fatal(err)
	}
	f.conversation = conversation.ID
	_, f.outsider, err = audit.Authenticate(ctx, admin.Username, adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	other, err := service.Create(ctx, owner, model)
	if err != nil {
		t.Fatal(err)
	}
	f.otherConversation = other.ID
	f.revokeAccess = func() {
		if _, err := db.Exec("DELETE FROM host_grants WHERE host_id=$1 AND user_id=$2", host, owner.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Title generation is independently covered; keep this provider exchange
	// scoped to the original tool call and its held continuation.
	if _, err := db.Exec("UPDATE ai_conversations SET title_generated=true WHERE id=$1", conversation.ID); err != nil {
		provider.Close()
		service.Close()
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inv, time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithAI(service).Register(router)
	f.server = httptest.NewServer(router)
	t.Cleanup(func() {
		f.releaseOnce.Do(func() { close(f.release) })
		service.Close()
		f.server.Close()
		provider.Close()
	})
	return f
}

func (f *aiBackgroundTransportFixture) request(t *testing.T, method, suffix string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	path := fmt.Sprintf("/api/ai/conversations/%d%s", f.conversation, suffix)
	req, err := http.NewRequestWithContext(ctx, method, f.server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.token})
	req.Header.Set("Origin", f.server.URL)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	want := http.StatusOK
	if suffix == "/stop" {
		want = http.StatusAccepted
	}
	if err != nil || response.StatusCode != want {
		t.Fatalf("%s %s: status=%d body=%s error=%v", method, path, response.StatusCode, body, err)
	}
	return body
}

func (f *aiBackgroundTransportFixture) detachAfterPartial(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/api/ai/conversations/%d/messages", f.server.URL, f.conversation),
		strings.NewReader(`{"content":"Read my authorized assets and describe their status."}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", f.server.URL)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.token})
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("SSE admission status=%d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"text":"transport partial"`) {
			// A browser refresh closes this HTTP observer. It is not Stop.
			return
		}
	}
	t.Fatalf("partial SSE response missing: %v", scanner.Err())
}

func (f *aiBackgroundTransportFixture) waitTurn(t *testing.T, status string, partial bool) aichat.Turn {
	t.Helper()
	deadline := time.Now().Add(7 * time.Second)
	var last aichat.Turn
	for time.Now().Before(deadline) {
		var turns []aichat.Turn
		if err := json.Unmarshal(f.request(t, http.MethodGet, ""), &turns); err != nil {
			t.Fatal(err)
		}
		if len(turns) != 1 {
			t.Fatalf("refresh created or lost a turn: %d", len(turns))
		}
		last = turns[0]
		segments, _ := json.Marshal(last.Segments)
		hasPartial := strings.Contains(last.Output, "transport partial") || bytes.Contains(segments, []byte("transport partial"))
		if last.Status == status && (!partial || hasPartial) {
			return last
		}
		if last.Status != "running" {
			t.Fatalf("unexpected terminal state while waiting for %s: status=%s error=%s", status, last.Status, last.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("refresh did not expose %s/partial=%v: %+v", status, partial, last)
	return aichat.Turn{}
}

func TestAIBackgroundRoundSurvivesSSEDisconnect(t *testing.T) {
	for _, stop := range []bool{false, true} {
		name := "complete after observer disconnect"
		if stop {
			name = "explicit stop after observer disconnect"
		}
		t.Run(name, func(t *testing.T) {
			f := newAIBackgroundTransportFixture(t)
			f.detachAfterPartial(t)
			running := f.waitTurn(t, "running", true)
			if len(running.Tools) != 1 || running.Tools[0].Status != "completed" || running.Tools[0].CallID != "transport-list" ||
				!bytes.Contains(running.Tools[0].Result, []byte("transport-host")) {
				t.Fatalf("refresh lost the actual authorized tool result: %+v", running.Tools)
			}
			select {
			case <-f.cancelled:
				t.Fatal("observer disconnect cancelled the upstream provider")
			default:
			}
			want := "completed"
			if stop {
				f.request(t, http.MethodPost, "/stop")
				want = "cancelled"
			} else {
				f.releaseOnce.Do(func() { close(f.release) })
			}
			final := f.waitTurn(t, want, true)
			if final.ID != running.ID || f.requests.Load() != 2 {
				t.Fatalf("detachment restarted the round: original=%v final=%v requests=%d", running.ID, final.ID, f.requests.Load())
			}
			if !stop && strings.TrimSpace(final.Output) != "transport partial complete" {
				t.Fatalf("detached round did not finish: %q", final.Output)
			}
			if stop {
				select {
				case <-f.cancelled:
				case <-time.After(3 * time.Second):
					t.Fatal("explicit Stop did not cancel the upstream provider")
				}
			}
		})
	}
}

func TestAITurnObservationIsReadOnlyAndScoped(t *testing.T) {
	f := newAIBackgroundTransportFixture(t)
	f.detachAfterPartial(t)
	running := f.waitTurn(t, "running", true)
	if running.Sequence == nil || *running.Sequence == 0 {
		t.Fatal("missing snapshot cursor")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	open := func(conversation idgen.ID, token, after string, status int) *http.Response {
		t.Helper()
		url := fmt.Sprintf("%s/api/ai/conversations/%d/turns/%d/events?after=%s", f.server.URL, conversation, running.ID, after)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != status {
			t.Fatalf("status=%d want=%d", resp.StatusCode, status)
		}
		return resp
	}
	open(f.conversation, "", "0", 401)
	open(f.conversation, f.outsider, "0", 404)
	open(f.otherConversation, f.token, "0", 404)
	open(f.conversation, f.token, "-1", 400)
	next := func(r *bufio.Scanner) map[string]any {
		t.Helper()
		for r.Scan() {
			line := r.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var e map[string]any
			if err := json.Unmarshal([]byte(line[6:]), &e); err != nil {
				t.Fatal(err)
			}
			for k := range e {
				switch k {
				case "turn_id", "sequence", "type", "text", "phase", "summary_state", "context_reading", "cache_usage", "error", "code", "status":
				default:
					t.Fatalf("unexpected observation field %s", k)
				}
			}
			return e
		}
		t.Fatalf("missing frame: %v", r.Err())
		return nil
	}
	resp := open(f.conversation, f.token, fmt.Sprint(*running.Sequence+10), 200)
	if e := next(bufio.NewScanner(resp.Body)); e["type"] != "sync" {
		t.Fatal("future cursor was accepted")
	}
	resp.Body.Close()
	observers := make([]*http.Response, 8)
	for i := range observers {
		after := *running.Sequence
		if i < 2 {
			after--
		}
		observers[i] = open(f.conversation, f.token, fmt.Sprint(after), 200)
		if i < 2 {
			e := next(bufio.NewScanner(observers[i].Body))
			if e["type"] != "text" || e["text"] != "transport partial" || e["sequence"] != float64(*running.Sequence) {
				t.Fatal("independent replay lost the public delta")
			}
		}
	}
	open(f.conversation, f.token, fmt.Sprint(*running.Sequence), 429)
	f.revokeAccess()
	f.releaseOnce.Do(func() { close(f.release) })
	stream := bufio.NewScanner(observers[0].Body)
	for {
		event := next(stream)
		if event["type"] == "sync" {
			break
		}
		if event["type"] == "error" {
			t.Fatalf("owner lost observation of their conversation after resource revocation: %v", event)
		}
	}
	for _, resp := range observers {
		resp.Body.Close()
	}
	if f.requests.Load() != 2 {
		t.Fatalf("observation restarted work: %d upstream requests", f.requests.Load())
	}
}
