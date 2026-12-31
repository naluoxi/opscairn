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
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

// Real PostgreSQL in an isolated schema plus a deterministic HTTP/SSE provider.
// This verifies our API/storage/transport boundary, not vendor cache hit rates.
func TestAIChatPrivacyLifecycleAndPersistence(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(985)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, adminPassword, err := audit.CreateUserWithRole(ctx, "ai-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner, ownerPassword, _ := audit.CreateUser(ctx, "ai-owner")
	other, otherPassword, _ := audit.CreateUser(ctx, "ai-other")
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := aichat.New(db, ids, vault, access, audit)
	defer service.Close()
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var mode atomic.Int32
	requested := make(chan map[string]json.RawMessage, 32)
	compactDecision := make(chan bool)
	ordinaryRelease := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var input map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&input)
		requested <- input
		if r.Header.Get("Authorization") != "Bearer provider-secret-test" {
			t.Error("key not sent after authorization")
		}
		if mode.Load() == 2 {
			w.WriteHeader(401)
			fmt.Fprint(w, "provider-secret-test opaque-secret internal-error")
			return
		}
		providerMode := mode.Load()
		if providerMode == 5 {
			select {
			case success := <-compactDecision:
				if !success {
					http.Error(w, "fixture failure", http.StatusBadGateway)
					return
				}
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if providerMode == 4 || providerMode == 5 {
			handoff := `{"decisions":[],"exact_values":[],"progress":["The user tested manual compaction."],"pending":[]}`
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", handoff)
			return
		}
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
		w.(http.Flusher).Flush()
		if providerMode == 6 {
			select {
			case <-ordinaryRelease:
			case <-r.Context().Done():
				return
			}
		}
		if mode.Load() == 1 {
			<-r.Context().Done()
			return
		}
		if mode.Load() == 3 {
			return
		}
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"rs_1","encrypted_content":"opaque-secret","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":1200,"output_tokens":1,"input_tokens_details":{"cached_tokens":1000}}}}`+"\n\n")
	}))
	defer provider.Close()
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithAI(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	login := func(user *auth.User, password string) string {
		t.Helper()
		_, token, err := audit.Authenticate(ctx, user.Username, password)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	adminToken, ownerToken, otherToken := login(admin, adminPassword), login(owner, ownerPassword), login(other, otherPassword)
	request := func(token, method, path string, input any, expected int) []byte {
		t.Helper()
		data, _ := json.Marshal(input)
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != expected {
			t.Fatalf("%s %s status=%d want=%d", method, path, response.StatusCode, expected)
		}
		if bytes.Contains(body, []byte("provider-secret-test")) || bytes.Contains(body, []byte("opaque-secret")) {
			t.Fatal("provider key/native thinking leaked to browser")
		}
		return body
	}
	request("", "GET", "/api/ai/models", nil, 401)
	request(ownerToken, "GET", "/api/ai/models?manage=1", nil, 403)
	secret := "provider-secret-test"
	input := aichat.ModelInput{Name: "test-provider", Protocol: "responses", BaseURL: provider.URL + "/v1", Model: "test-model", SystemPrompt: "stable platform prompt", MaxOutputTokens: 4096, CacheMode: "default", Enabled: true, APIKey: &secret}
	request(ownerToken, "POST", "/api/ai/models", input, 403)
	for _, protocol := range []string{"chat-completions", "anthropic"} {
		incompatible := input
		incompatible.Protocol, incompatible.CacheMode = protocol, "responses-explicit"
		request(adminToken, "POST", "/api/ai/models", incompatible, 400)
	}
	for _, percent := range []int{0, -1, 100} {
		invalid := input
		invalid.CompactionPercent = &percent
		request(adminToken, "POST", "/api/ai/models", invalid, 400)
	}
	var created struct {
		ID idgen.ID `json:"id"`
	}
	json.Unmarshal(request(adminToken, "POST", "/api/ai/models", input, 200), &created)
	modelID := created.ID
	if !bytes.Contains(request(adminToken, "GET", "/api/ai/models?manage=1", nil, 200), []byte(`"compaction_percent":90`)) {
		t.Fatal("missing default compaction percentage")
	}
	var encrypted []byte
	if err := db.QueryRow("SELECT encrypted_key FROM ai_models WHERE id=$1", modelID).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(secret)) {
		t.Fatal("key stored in plaintext")
	}
	list := request(ownerToken, "GET", "/api/ai/models", nil, 200)
	if bytes.Contains(list, []byte(provider.URL)) || bytes.Contains(list, []byte("stable platform prompt")) {
		t.Fatal("admin model configuration exposed")
	}
	create := func(token string) idgen.ID {
		t.Helper()
		var result struct {
			ID idgen.ID `json:"id"`
		}
		json.Unmarshal(request(token, "POST", "/api/ai/conversations", map[string]any{"model_id": modelID}, 201), &result)
		return result.ID
	}
	conversation := create(ownerToken)
	base := fmt.Sprintf("/api/ai/conversations/%d", conversation)
	request(otherToken, "GET", base, nil, 404)
	request(adminToken, "GET", base, nil, 404)
	request(adminToken, "POST", base+"/stop", nil, 404)
	request("", "POST", base+"/compact", nil, 401)
	request(otherToken, "POST", base+"/compact", nil, 404)
	request(adminToken, "POST", base+"/compact", nil, 404)
	if body := request(ownerToken, "POST", base+"/compact", nil, 200); !bytes.Contains(body, []byte(`"compacted":false`)) {
		t.Fatal("empty conversation unexpectedly compacted", string(body))
	}
	if string(request(adminToken, "GET", "/api/ai/conversations", nil, 200)) != "[]" {
		t.Fatal("admin sees another user's conversation")
	}
	request(otherToken, "POST", base+"/messages", map[string]string{"content": "unauthorized"}, 404)
	request(otherToken, "DELETE", base, nil, 404)
	if calls.Load() != 0 {
		t.Fatal("unauthorized provider dispatch")
	}
	t.Run("manual compaction", func(t *testing.T) {
		path := fmt.Sprintf("/api/ai/conversations/%d", create(ownerToken))
		request(ownerToken, "POST", path+"/messages", map[string]string{"content": "test manual compaction"}, 200)
		if req := <-requested; req["prompt_cache_options"] != nil || bytes.Contains(req["input"], []byte("prompt_cache_breakpoint")) {
			t.Fatal("default cache mode sent explicit directives")
		}
		before := calls.Load()
		foreign := httptest.NewRequest("POST", server.URL+path+"/compact", nil)
		foreign.AddCookie(&http.Cookie{Name: sessionCookie, Value: ownerToken})
		foreign.Header.Set("Origin", "https://another.example")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, foreign)
		if recorder.Code != http.StatusForbidden || calls.Load() != before {
			t.Fatal("cross-origin compaction was admitted")
		}

		defer mode.Store(0)
		mode.Store(2)
		if body := request(ownerToken, "POST", path+"/compact", nil, 502); !bytes.Contains(body, []byte(`"code":"model_request_failed"`)) {
			t.Fatal("unexpected upstream failure", string(body))
		}
		<-requested
		mode.Store(4)
		var result aichat.CompactResult
		if err := json.Unmarshal(request(ownerToken, "POST", path+"/compact", nil, 200), &result); err != nil || !result.Compacted {
			t.Fatal("completed conversation did not compact", result, err)
		}
		<-requested
		if body := request(ownerToken, "POST", path+"/compact", nil, 200); !bytes.Contains(body, []byte(`"compacted":false`)) {
			t.Fatal("repeat compaction did not report a no-op", string(body))
		}
		var turns []aichat.Turn
		if err := json.Unmarshal(request(ownerToken, "GET", path, nil, 200), &turns); err != nil || len(turns) != 1 || calls.Load() != before+2 {
			t.Fatal("manual compaction created an extra turn or model request", len(turns), calls.Load(), err)
		}
		last := turns[0]
		if last.ManualCompaction == nil || result.Usage == nil || last.ID != result.ThroughTurnID ||
			last.ManualCompaction.ModelID != modelID || last.ManualCompaction.ContextTokens != result.Usage.ContextTokens ||
			last.Usage.InputTokens != 1200 {
			t.Fatal("reload did not preserve the checkpoint estimate separately from the turn's original usage")
		}
		mode.Store(0)
		request(ownerToken, "POST", path+"/messages", map[string]string{"content": "continue after compaction"}, 200)
		<-requested
		var reloaded []aichat.Turn
		if err := json.Unmarshal(request(ownerToken, "GET", path, nil, 200), &reloaded); err != nil || len(reloaded) != 2 {
			t.Fatal("failed to reload both turns after compaction", err)
		}
		covered, following := reloaded[0], reloaded[1]
		if covered.ID != result.ThroughTurnID || covered.ManualCompaction == nil ||
			covered.ManualCompaction.ContextTokens != result.Usage.ContextTokens || following.ManualCompaction != nil {
			t.Fatal("checkpoint estimate must stay attached to the turn it covered")
		}
		if report := following.Usage.ContextReport; report == nil || report.ContextTokens != 1201 {
			t.Fatal("next ordinary turn did not return its own provider-reported occupancy")
		}
		request(ownerToken, "PATCH", path, map[string]bool{"archived": true}, 204)
		request(ownerToken, "POST", path+"/compact", nil, 404)
	})
	t.Run("accepted compaction survives client disconnect", func(t *testing.T) {
		defer mode.Store(0)
		defer close(compactDecision)
		conversation := create(ownerToken)
		path := fmt.Sprintf("/api/ai/conversations/%d", conversation)
		for _, route := range router.Routes() {
			if route.Method == "GET" && route.Path == "/api/ai/conversations/:conversation_id/compact" {
				t.Fatal("compression status must come from the existing conversation read")
			}
		}
		history := func(count int) []aichat.Turn {
			t.Helper()
			body := request(ownerToken, "GET", path, nil, 200)
			var rows []aichat.Turn
			if err := json.Unmarshal(body, &rows); err != nil || len(rows) != count || bytes.Contains(body, []byte(`"operation_id"`)) {
				t.Fatal("unexpected conversation rows or exposed internal identifier", err)
			}
			return rows
		}
		admitted := func(body []byte, through idgen.ID) {
			t.Helper()
			var reply struct {
				Status        string   `json:"status"`
				ThroughTurnID idgen.ID `json:"through_turn_id"`
			}
			if err := json.Unmarshal(body, &reply); err != nil || reply.Status != "running" ||
				reply.ThroughTurnID != through || bytes.Contains(body, []byte(`"operation_id"`)) {
				t.Fatal("async reply did not identify the real covered turn", err)
			}
		}
		history(0)
		request(ownerToken, "POST", path+"/messages", map[string]string{"content": "First recorded result"}, 200)
		<-requested
		first := history(1)[0]
		if first.ManualCompactionStatus != nil || first.ManualCompactionActivity != nil || first.ConversationCache == nil {
			t.Fatal("ordinary history without a manual command acquired compression state")
		}
		priorCache := *first.ConversationCache
		before := calls.Load()
		mode.Store(5)
		clientCtx, cancelClient := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancelClient()
		req, err := http.NewRequestWithContext(clientCtx, "POST", server.URL+path+"/compact?async=1", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Close = true
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: ownerToken})
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		cancelClient()
		if err != nil || response.StatusCode != http.StatusAccepted {
			t.Fatal("operation was not accepted while the provider was blocked", response.StatusCode, err)
		}
		admitted(body, first.ID)
		select {
		case <-requested:
		case <-time.After(5 * time.Second):
			t.Fatal("accepted operation did not dispatch its summary")
		}
		eventPath := func(turn idgen.ID) string {
			return fmt.Sprintf("%s/turns/%d/events?after=0", path, turn)
		}
		request(otherToken, "GET", path, nil, 404)
		request(otherToken, "GET", eventPath(first.ID), nil, 404)
		running := history(1)[0]
		if running.ID != first.ID || running.Status != "completed" || running.ManualCompactionStatus == nil ||
			running.ManualCompactionStatus.Status != "running" || running.ManualCompactionActivity != nil ||
			running.ConversationCache == nil || *running.ConversationCache != priorCache {
			t.Fatal("manual activity changed the original turn, or its cache totals, before summary usage arrived")
		}
		admitted(request(ownerToken, "POST", path+"/compact?async=1", nil, 202), first.ID)
		request(ownerToken, "POST", path+"/messages", map[string]string{"content": "busy turn"}, 429)
		request(ownerToken, "POST", path+"/compact", nil, 429)
		observe := func(ctx context.Context, through idgen.ID) (io.ReadCloser, *bufio.Reader) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+eventPath(through), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: ownerToken})
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(response.Body)
			line, err := reader.ReadString('\n')
			if err != nil || response.StatusCode != 200 || line != ": connected\n" {
				response.Body.Close()
				t.Fatal("could not connect to the real turn event stream", err)
			}
			return response.Body, reader
		}
		// Closing a stream is a normal navigation event. Reopen on the same actual turn
		// and let the replacement stream signal when the conversation should be read.
		detachCtx, detach := context.WithTimeout(t.Context(), 5*time.Second)
		firstStream, _ := observe(detachCtx, first.ID)
		detach()
		firstStream.Close()
		finishWithObserver := func(through idgen.ID, success bool) {
			t.Helper()
			observerCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stream, reader := observe(observerCtx, through)
			defer stream.Close()
			type observation struct {
				frame []byte
				err   error
			}
			closed := make(chan observation, 1)
			go func() {
				frame, err := io.ReadAll(reader)
				closed <- observation{frame, err}
			}()
			select {
			case <-closed:
				t.Fatal("turn stream closed before the blocked summary produced a terminal result")
			case <-time.After(50 * time.Millisecond):
			}
			select {
			case compactDecision <- success:
			case <-observerCtx.Done():
				t.Fatal("no summary request survived to receive the provider response")
			}
			reply := <-closed
			line := strings.TrimPrefix(strings.TrimSpace(string(reply.frame)), "data: ")
			var delta aichat.TurnDelta
			if reply.err != nil || json.Unmarshal([]byte(line), &delta) != nil || delta.Type != "sync" ||
				delta.TurnID != through || bytes.Contains(reply.frame, []byte(`"operation_id"`)) {
				t.Fatalf("existing turn event stream did not synchronize the same history row: %+v %v", delta, reply.err)
			}
		}
		finishWithObserver(first.ID, true)
		completed := history(1)[0]
		if completed.ID != first.ID || completed.ManualCompactionStatus == nil || completed.ManualCompactionStatus.Status != "completed" ||
			!completed.ManualCompactionStatus.Compacted || completed.ManualCompaction == nil || completed.ManualCompactionActivity == nil ||
			completed.ManualCompactionActivity.DurationMS <= 0 || calls.Load() != before+1 {
			t.Fatal("accepted command did not publish exactly one summary on its original history row")
		}
		snapshot := func(query string) string {
			t.Helper()
			var raw string
			if err := db.QueryRow(query, conversation).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			return raw
		}
		const checkpoints = "SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id)::text FROM ai_context_checkpoints c WHERE conversation_id=$1"
		const turns = "SELECT jsonb_agg(to_jsonb(t) ORDER BY t.id)::text FROM ai_turns t WHERE conversation_id=$1"
		savedCheckpoint := snapshot(checkpoints)
		mode.Store(0)
		request(ownerToken, "POST", path+"/messages", map[string]string{"content": "New terminal input"}, 200)
		<-requested
		originalTurns := snapshot(turns)
		mode.Store(5)
		second := history(2)[1]
		admitted(request(ownerToken, "POST", path+"/compact?async=1", nil, 202), second.ID)
		<-requested
		finishWithObserver(second.ID, false)
		rows := history(2)
		failed := rows[1]
		if rows[0].ID != first.ID || rows[0].ManualCompaction == nil || *rows[0].ManualCompaction != *completed.ManualCompaction ||
			rows[0].ManualCompactionActivity == nil || *rows[0].ManualCompactionActivity != *completed.ManualCompactionActivity || failed.ManualCompactionActivity != nil ||
			failed.ID != second.ID || failed.ManualCompactionStatus == nil || failed.ManualCompactionStatus.Status != "failed" ||
			failed.ManualCompactionStatus.ErrorCode != "model_request_failed" || failed.ManualCompactionStatus.Compacted ||
			calls.Load() != before+3 || snapshot(checkpoints) != savedCheckpoint || snapshot(turns) != originalTurns {
			t.Fatal("failed command changed the previous checkpoint, real turns, or model request count")
		}
	})
	streamFinished := map[idgen.ID]time.Time{}
	for _, text := range []string{"one", "two"} {
		body := request(ownerToken, "POST", base+"/messages", map[string]string{"content": text}, 200)
		if !bytes.Contains(body, []byte(`"status":"completed"`)) || !bytes.Contains(body, []byte(`"cache_read_tokens":1000`)) {
			t.Fatal("stream completion/usage missing")
		}
		for _, line := range strings.Split(string(body), "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event aichat.Event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == "start" && event.Turn != nil && event.Turn.FinishedAt != nil {
				t.Fatal("running turn has a fabricated finish time")
			}
			if event.Type == "done" && event.Turn != nil {
				if event.Turn.FinishedAt == nil || event.Turn.FinishedAt.Before(event.Turn.CreatedAt) {
					t.Fatal("completed stream lacks its actual finish time")
				}
				streamFinished[event.Turn.ID] = *event.Turn.FinishedAt
			}
		}
	}
	if len(streamFinished) != 2 {
		t.Fatal("completed stream timestamps missing")
	}
	first, second := <-requested, <-requested
	if strings.Contains(string(first["input"]), "two") || !strings.Contains(string(second["input"]), "opaque-secret") {
		t.Fatal("native multi-turn replay lost")
	}
	turns := request(ownerToken, "GET", base, nil, 200)
	if !bytes.Contains(turns, []byte(`"input":"two"`)) {
		t.Fatal("history not persisted")
	}
	var persisted []aichat.Turn
	if err := json.Unmarshal(turns, &persisted); err != nil {
		t.Fatal(err)
	}
	for _, turn := range persisted {
		if turn.FinishedAt == nil || !turn.FinishedAt.Equal(streamFinished[turn.ID]) {
			t.Fatal("history finish time differs from the durable stream completion")
		}
	}
	startWaiting := func(path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("POST", server.URL+path+"/messages", strings.NewReader(`{"content":"wait"}`))
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: ownerToken})
		req.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 200 {
			t.Fatal("stream admission failed")
		}
		select {
		case <-requested:
		case <-time.After(3 * time.Second):
			t.Fatal("provider not called")
		}
		return response
	}
	t.Run("compaction from another tab during an ordinary response", func(t *testing.T) {
		conversation := create(ownerToken)
		path := fmt.Sprintf("/api/ai/conversations/%d", conversation)
		secondSession := login(owner, ownerPassword)
		before := calls.Load()
		mode.Store(6)
		defer mode.Store(0)
		response := startWaiting(path)
		defer response.Body.Close()
		release := sync.OnceFunc(func() { close(ordinaryRelease) })
		defer release()
		for _, suffix := range []string{"/compact?async=1", "/compact"} {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			req, err := http.NewRequestWithContext(ctx, "POST", server.URL+path+suffix, nil)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: secondSession})
			conflict, err := http.DefaultClient.Do(req)
			if err != nil {
				cancel()
				t.Fatal("compaction did not reject the busy conversation immediately", err)
			}
			var problem struct{ Code string }
			err = json.NewDecoder(conflict.Body).Decode(&problem)
			conflict.Body.Close()
			cancel()
			if err != nil || conflict.StatusCode != http.StatusTooManyRequests || problem.Code != "ai_busy" {
				t.Fatalf("%s returned HTTP %d, code %q, decode %v", suffix, conflict.StatusCode, problem.Code, err)
			}
		}
		var running, total, messages, checkpoints int
		var accepted bool
		err := db.QueryRow(`SELECT count(*) FILTER (WHERE status='running'), count(*),
			(SELECT count(*) FROM ai_user_messages WHERE conversation_id=$1),
			(SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1),
			(SELECT compaction_usage ? 'operation' FROM ai_conversations WHERE id=$1)
			FROM ai_turns WHERE conversation_id=$1`, conversation).Scan(&running, &total, &messages, &checkpoints, &accepted)
		if err != nil || running != 1 || total != 1 || messages != 0 || checkpoints != 0 || accepted || calls.Load() != before+1 {
			t.Fatal("busy rejection queued a command or disturbed the only active turn", running, total, messages, checkpoints, accepted, calls.Load(), err)
		}
		release()
		body, err := io.ReadAll(response.Body)
		if err != nil || !bytes.Contains(body, []byte(`"status":"completed"`)) || calls.Load() != before+1 {
			t.Fatal("ordinary response did not finish normally after both rejections", err)
		}
		mode.Store(4)
		var result aichat.CompactResult
		if err := json.Unmarshal(request(secondSession, "POST", path+"/compact", nil, 200), &result); err != nil || !result.Compacted {
			t.Fatal("explicit compaction after the turn completed failed", err)
		}
		<-requested
		var turns []aichat.Turn
		if err := json.Unmarshal(request(secondSession, "GET", path, nil, 200), &turns); err != nil || len(turns) != 1 ||
			turns[0].ID != result.ThroughTurnID || turns[0].Status != "completed" || turns[0].ManualCompactionActivity == nil || calls.Load() != before+2 {
			t.Fatal("expected one genuine completed turn and one explicitly requested summary", err)
		}
	})
	mode.Store(1)
	response := startWaiting(base)
	request(ownerToken, "POST", base+"/compact", nil, 429)
	request(ownerToken, "POST", base+"/messages", map[string]string{"content": "duplicate"}, 429)
	request(ownerToken, "DELETE", base, nil, 429)
	request(ownerToken, "POST", base+"/stop", nil, 202)
	stopped, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if !bytes.Contains(stopped, []byte(`"status":"cancelled"`)) {
		t.Fatal("stop did not close upstream and persist partial reply")
	}
	mode.Store(0)
	request(ownerToken, "POST", base+"/messages", map[string]string{"content": "after stop"}, 200)
	replay := <-requested
	if !strings.Contains(string(replay["input"]), `"wait"`) || !strings.Contains(string(replay["input"]), "Historical turn status: cancelled") {
		t.Fatal("cancelled user input or explicit incomplete status lost")
	}
	mode.Store(3)
	incomplete := request(ownerToken, "POST", base+"/messages", map[string]string{"content": "incomplete"}, 200)
	<-requested
	if !bytes.Contains(incomplete, []byte(`"status":"failed"`)) {
		t.Fatal("incomplete response treated as complete")
	}
	mode.Store(2)
	failure := request(ownerToken, "POST", base+"/messages", map[string]string{"content": "upstream error"}, 200)
	<-requested
	if !bytes.Contains(failure, []byte("HTTP 401")) {
		t.Fatal("safe upstream error status missing")
	}
	mode.Store(1)
	response = startWaiting(base)
	input.APIKey = nil
	input.CacheMode = "responses-explicit"
	percent := 65
	input.CompactionPercent = &percent
	request(adminToken, "PUT", fmt.Sprintf("/api/ai/models/%d", modelID), input, 200)
	stopped, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if !bytes.Contains(stopped, []byte(`"status":"cancelled"`)) {
		t.Fatal("profile change did not stop admitted request")
	}
	request(ownerToken, "POST", base+"/messages", map[string]string{"content": "old profile"}, 409)
	// An older editor omitting the field must not reset the stored threshold.
	input.CompactionPercent = nil
	request(adminToken, "PUT", fmt.Sprintf("/api/ai/models/%d", modelID), input, 200)
	// A new model revision admits new conversations, but session revocation
	// stops the live request independently of asset/terminal permissions.
	next := create(ownerToken)
	nextBase := fmt.Sprintf("/api/ai/conversations/%d", next)
	var models []aichat.Model
	if err := json.Unmarshal(request(adminToken, "GET", "/api/ai/models?manage=1", nil, 200), &models); err != nil || len(models) != 1 || models[0].CacheMode != "responses-explicit" || models[0].CompactionPercent != percent {
		t.Fatal("model settings did not round trip")
	}
	mode.Store(0)
	request(ownerToken, "POST", nextBase+"/messages", map[string]string{"content": "check cache directives"}, 200)
	if req := <-requested; string(req["prompt_cache_options"]) != `{"mode":"implicit"}` || !bytes.Contains(req["input"], []byte(`"prompt_cache_breakpoint":{"mode":"explicit"}`)) {
		t.Fatal("missing opted-in cache directives")
	}
	mode.Store(1)
	response = startWaiting(nextBase)
	if err := audit.RevokeSession(ctx, ownerToken); err != nil {
		t.Fatal(err)
	}
	stopped, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if !bytes.Contains(stopped, []byte(`"status":"cancelled"`)) {
		t.Fatal("revoked session kept generating")
	}
	ownerToken = login(owner, ownerPassword)
	// Admission audit is mandatory: failure rolls back the turn and prevents
	// any provider request. No user content is placed in audit detail.
	_, err = db.Exec(`CREATE FUNCTION deny_ai_start() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='ai.chat.start' THEN RAISE EXCEPTION 'test audit unavailable'; END IF; RETURN NEW; END $$;
CREATE TRIGGER deny_ai_start BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION deny_ai_start()`)
	if err != nil {
		t.Fatal(err)
	}
	count := calls.Load()
	request(ownerToken, "POST", nextBase+"/messages", map[string]string{"content": "audit unavailable"}, 500)
	if calls.Load() != count {
		t.Fatal("provider called without admission audit")
	}
	if _, err := db.Exec("DROP TRIGGER deny_ai_start ON audit_logs; DROP FUNCTION deny_ai_start()"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO ai_turns (id,conversation_id,user_id,input,status) VALUES ($1,$2,$3,'crash','running')", ids.NewID(), next, owner.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	recovered := request(ownerToken, "GET", nextBase, nil, 200)
	if !bytes.Contains(recovered, []byte(`"status":"interrupted"`)) {
		t.Fatal("startup did not mark interrupted request")
	}
	if calls.Load() != count {
		t.Fatal("startup replayed a request")
	}
	request(ownerToken, "DELETE", base, nil, 204)
	request(ownerToken, "GET", base, nil, 404)
	request(ownerToken, "DELETE", nextBase, nil, 204)
}
