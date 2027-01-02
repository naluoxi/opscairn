package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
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

func TestAIReasoningCapabilitiesPersistAndGateProvider(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(982)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, adminPassword, err := audit.CreateUserWithRole(ctx, "capability-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner, ownerPassword, err := audit.CreateUser(ctx, "capability-owner")
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, _ := audit.Authenticate(ctx, admin.Username, adminPassword)
	_, ownerToken, _ := audit.Authenticate(ctx, owner.Username, ownerPassword)
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := aichat.New(db, ids, vault, access, audit)
	defer service.Close()
	var mu sync.Mutex
	var requests []map[string]json.RawMessage
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"local fixture\"}]}]}}\n\n")
	}))
	defer provider.Close()
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithAI(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	request := func(token, method, path string, input any, expected int) []byte {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != expected {
			t.Fatalf("%s %s: status=%d want=%d body=%s err=%v", method, path, response.StatusCode, expected, body, err)
		}
		return body
	}
	config := aichat.ModelInput{Name: "Legacy endpoint", Protocol: "responses", BaseURL: provider.URL,
		Model: "local-fixture", MaxOutputTokens: 16384, Reasoning: "high", CacheMode: "default", Enabled: true}
	keyEnabled, ttl := true, "12h"
	config.UsePromptCacheKey, config.PromptCacheTTL = &keyEnabled, &ttl
	id, err := service.SaveModel(ctx, admin, 0, config)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, owner, id)
	if err != nil || conversation.Reasoning != "high" {
		t.Fatal("legacy default lost", err)
	}
	modelPath := fmt.Sprintf("/api/ai/models/%d", id)
	messagePath := fmt.Sprintf("/api/ai/conversations/%d/messages", conversation.ID)
	config.ReasoningCapabilities = json.RawMessage(`{"named_efforts":["low","max"]}`)
	request(ownerToken, "PUT", modelPath, config, 403)
	request(adminToken, "PUT", modelPath, config, 200)
	// An old client editing unrelated fields must not remove the declaration.
	config.Name, config.ReasoningCapabilities = "Renamed endpoint", nil
	config.UsePromptCacheKey, config.PromptCacheTTL = nil, nil
	request(adminToken, "PUT", modelPath, config, 200)
	var listed []aichat.Model
	if err := json.Unmarshal(request(ownerToken, "GET", "/api/ai/models", nil, 200), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ReasoningCapabilities == nil || len(listed[0].ReasoningCapabilities.NamedEfforts) != 2 || listed[0].Reasoning != "high" || listed[0].BaseURL != "" {
		t.Fatal("declaration/default persistence or public model projection incorrect")
	}
	// The inherited old choice remains stored, but cannot pass the new contract.
	request(ownerToken, "POST", messagePath, map[string]any{"content": "invalid old choice", "model_id": id}, 400)
	request(ownerToken, "POST", messagePath, map[string]any{"content": "invalid explicit choice", "model_id": id, "reasoning": "none", "thinking_budget": 0}, 400)
	var turns int
	var savedReasoning string
	if err := db.QueryRow("SELECT count(*) FROM ai_turns WHERE conversation_id=$1", conversation.ID).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT reasoning FROM ai_conversations WHERE id=$1", conversation.ID).Scan(&savedReasoning); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	calls := len(requests)
	mu.Unlock()
	if calls != 0 || turns != 0 || savedReasoning != "high" {
		t.Fatal("rejected request reached provider or changed history")
	}
	request(ownerToken, "POST", messagePath, map[string]any{"content": "valid choice", "model_id": id, "reasoning": "low", "thinking_budget": 0}, 200)
	request(ownerToken, "POST", messagePath, map[string]any{"content": "provider default", "model_id": id, "reasoning": "", "thinking_budget": 0}, 200)
	mu.Lock()
	if len(requests) != 2 || string(requests[0]["reasoning"]) != `{"effort":"low"}` || requests[1]["reasoning"] != nil {
		t.Error("named effort/default wire parameters incorrect")
	} else if key := string(requests[0]["prompt_cache_key"]); key == "" || key != string(requests[1]["prompt_cache_key"]) || string(requests[1]["prompt_cache_options"]) != `{"mode":"implicit","ttl":"12h"}` {
		t.Error("model update lost the conversation cache key or lifetime")
	}
	mu.Unlock()
	config.EffortFormat = "numeric"
	config.ReasoningCapabilities = json.RawMessage(`{"named_efforts":[],"numeric_range":{"min":25,"max":75}}`)
	request(adminToken, "PUT", modelPath, config, 200)
	request(ownerToken, "POST", messagePath, map[string]any{"content": "out of range", "model_id": id, "reasoning": "76"}, 400)
	request(ownerToken, "POST", messagePath, map[string]any{"content": "numeric", "model_id": id, "reasoning": "37"}, 200)
	mu.Lock()
	if len(requests) != 3 || string(requests[2]["reasoning"]) != `{"effort":37}` {
		t.Error("numeric effort was mapped, quoted, or sent after rejection")
	}
	mu.Unlock()
	// Explicit null is the only way to return this declaration to compatibility.
	config.ReasoningCapabilities = json.RawMessage("null")
	request(adminToken, "PUT", modelPath, config, 200)
	request(ownerToken, "POST", messagePath, map[string]any{"content": "legacy numeric", "model_id": id, "reasoning": "99"}, 200)
	if err := json.Unmarshal(request(adminToken, "GET", "/api/ai/models?manage=1", nil, 200), &listed); err != nil || listed[0].ReasoningCapabilities != nil {
		t.Fatal("explicit compatibility reset was not persisted", err)
	}
	config.ReasoningCapabilities = json.RawMessage(`{"supports_adaptive":true}`)
	request(adminToken, "PUT", modelPath, config, 400)
	// A rejected edit must leave the saved endpoint usable and unchanged.
	if err := json.Unmarshal(request(adminToken, "GET", "/api/ai/models?manage=1", nil, 200), &listed); err != nil || listed[0].ReasoningCapabilities != nil {
		t.Fatal("invalid declaration partially saved", err)
	}
}
