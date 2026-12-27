package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

func TestAIConversationCursorAndDirectLookup(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(980)
	sessions := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, sessions, ids)
	admin, adminPassword, _ := sessions.CreateUserWithRole(ctx, "cursor-admin", "admin")
	owner, ownerPassword, _ := sessions.CreateUser(ctx, "cursor-owner")
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := aichat.New(db, ids, vault, access, sessions)
	defer service.Close()
	model, err := service.SaveModel(ctx, admin, 0, aichat.ModelInput{
		Name: "cursor model", Protocol: "responses", BaseURL: "http://127.0.0.1:1",
		Model: "cursor-model", MaxOutputTokens: 4096, CacheMode: "default", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately give every row the same timestamp, so only the ID breaks ties.
	if _, err := db.ExecContext(ctx, `INSERT INTO ai_conversations
		(id,user_id,model_id,model_version,title,title_generated,archived,updated_at)
		SELECT n,$1,$2,1,CASE WHEN n=1 THEN 'Old % title' WHEN n IN (2,3) THEN '新对话' ELSE 'History' END,n<>2,n=206,now()
		FROM generate_series(1,206) n`, owner.ID, model); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), sessions, access, false, time.Hour, false).WithAI(service).Register(router)
	_, ownerToken, err := sessions.Authenticate(ctx, owner.Username, ownerPassword)
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, err := sessions.Authenticate(ctx, admin.Username, adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/ai/conversations"
	get := func(token, suffix string, status int, data any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path+suffix, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		if recorder.Code != status {
			t.Fatalf("GET %s: got %d, want %d (%s)", suffix, recorder.Code, status, recorder.Body)
		}
		if data != nil {
			if err := json.Unmarshal(recorder.Body.Bytes(), data); err != nil {
				t.Fatal(err)
			}
		}
	}
	var legacy []aichat.Conversation
	get(ownerToken, "", 200, &legacy)
	if len(legacy) != 200 {
		t.Fatalf("legacy list returned %d items", len(legacy))
	}
	query := "?limit=50"
	expectedID := idgen.ID(205)
	for i, size := range []int{50, 50, 50, 50, 5} {
		var page aichat.ConversationPage
		get(ownerToken, query, 200, &page)
		if len(page.Items) != size || (page.NextCursor != "") != (i < 4) {
			t.Fatalf("page %d got %d items with cursor %q", i+1, len(page.Items), page.NextCursor)
		}
		for _, item := range page.Items {
			if item.ID != expectedID {
				t.Fatalf("page %d got id %d, want %d", i+1, item.ID, expectedID)
			}
			expectedID--
		}
		query = "?limit=50&cursor=" + url.QueryEscape(page.NextCursor)
	}
	var matching, archive aichat.ConversationPage
	get(ownerToken, "?limit=50&search=old%20%25", 200, &matching)
	if len(matching.Items) != 1 || matching.Items[0].ID != 1 {
		t.Fatalf("search returned %+v", matching.Items)
	}
	// The pending title and a chosen title can have identical stored text.
	for search, wantID := range map[string]idgen.ID{"New ch": 2, "新对话": 3} {
		get(ownerToken, "?limit=50&untitled_label=New%20chat&search="+url.QueryEscape(search), 200, &matching)
		if len(matching.Items) != 1 || matching.Items[0].ID != wantID {
			t.Fatalf("display title search %q returned %+v", search, matching.Items)
		}
	}
	get(ownerToken, "?limit=50&archived=true", 200, &archive)
	if len(archive.Items) != 1 || archive.Items[0].ID != 206 {
		t.Fatalf("archive returned %+v", archive.Items)
	}
	var item aichat.Conversation
	get(ownerToken, "/1/metadata", 200, &item)
	if item.ID != 1 || item.Archived {
		t.Fatalf("unexpected active metadata %+v", item)
	}
	get(ownerToken, "/206/metadata", 200, &item)
	if item.ID != 206 || !item.Archived {
		t.Fatalf("unexpected archive metadata %+v", item)
	}
	get(adminToken, "/1/metadata", 404, nil)
	get(ownerToken, "?limit=51", 400, nil)
	get(ownerToken, "?limit=50&cursor=invalid", 400, nil)
}

func TestAIConversationMenuAndPostEndTitles(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(982)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, _ := audit.CreateUserWithRole(ctx, "menu-admin", "admin")
	owner, password, _ := audit.CreateUser(ctx, "menu-owner")
	other, _, _ := audit.CreateUser(ctx, "menu-other")
	_, token, err := audit.Authenticate(ctx, owner.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := aichat.New(db, ids, vault, access, audit).WithConversationTitles()
	type titleMessage struct{ Role, Content string }
	titleStarted := make(chan []titleMessage, 4)
	releases := make(chan chan struct{}, 4)
	var ended atomic.Bool
	var titleCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		text := "first answer"
		if strings.Contains(string(raw), "Output only the title,") {
			if !ended.Load() {
				t.Error("title started before END")
			}
			if strings.Contains(string(raw), "opaque-never-title") || len(body["tools"]) > 0 {
				t.Error("native state or tools sent to title worker")
			}
			var messages []titleMessage
			if err := json.Unmarshal(body["input"], &messages); err != nil || len(messages) != 2 {
				t.Error("invalid title input")
				return
			}
			titleCalls.Add(1)
			titleStarted <- messages
			release := <-releases
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			text = "每月账单整理"
			if strings.Contains(messages[0].Content, "title in American English from") {
				text = "Organizing monthly bills"
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", text, text)
	}))
	defer provider.Close()
	defer service.Close()
	peer := proxyfixture.Start(t, "socks5", provider.Listener.Addr().String(), "", "")
	model, err := service.SaveModel(ctx, admin, 0, aichat.ModelInput{Proxy: &outboundproxy.Input{Type: "socks5", Address: peer.Address}, Name: "selected model", Protocol: "responses", BaseURL: provider.URL, Model: "selected-model", MaxOutputTokens: 4096, CacheMode: "default", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	run := func(id idgen.ID, question string) {
		t.Helper()
		current, err := service.Start(ctx, owner, token, id, question)
		if err != nil {
			t.Fatal(err)
		}
		turn := current.Execute(func(e aichat.Event) error {
			if e.Type == "done" {
				ended.Store(true)
			}
			return nil
		})
		if turn.Status != "completed" {
			t.Fatal(turn.Error)
		}
	}
	waitTitleRequest := func(language, question string) {
		t.Helper()
		select {
		case messages := <-titleStarted:
			if messages[0].Role != "system" || !strings.Contains(messages[0].Content, "title in "+language+" from") ||
				messages[1].Role != "user" || messages[1].Content != "User: "+question+"\nAssistant: first answer" {
				t.Fatalf("unexpected title request for %s: %+v", language, messages)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("title worker did not start")
		}
	}
	waitTitle := func(id idgen.ID, want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			item, err := service.Conversation(ctx, owner, id)
			if err != nil {
				t.Fatal(err)
			}
			if item.TitleGenerated {
				if item.Title != want {
					t.Fatalf("got title %q, want %q", item.Title, want)
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("title not persisted")
	}
	conversation, _ := service.Create(ctx, owner, model)
	release := make(chan struct{})
	releases <- release
	const englishQuestion = "How should I organize my monthly bills?"
	run(conversation.ID, englishQuestion)
	waitTitleRequest("Simplified Chinese", englishQuestion)
	if peer.Accepted.Load() != 2 {
		t.Fatal("the first turn and automatic title must both reach the selected model proxy")
	}
	// Title generation must not retain the per-user generation slot.
	run(conversation.ID, "Thanks!")
	close(release)
	waitTitle(conversation.ID, "每月账单整理")
	if titleCalls.Load() != 1 {
		t.Fatal("title generated more than once")
	}
	// Both turns and the overlapping title job target this conversation.
	// Each start must match only its own finish.
	for action, want := range map[string]int{"ai.chat": 2, "ai.title": 1} {
		groups, err := audit.AuditOperations(ctx, admin, auth.AuditFilter{Target: fmt.Sprint(conversation.ID), Action: action}, 1, "")
		if err != nil || len(groups.Items) != want {
			t.Fatalf("got %d groups for %s, want %d: %v", len(groups.Items), action, want, err)
		}
		for _, item := range groups.Items {
			if item.EventCount != 2 || item.Status != "succeeded" {
				t.Fatalf("unexpected %s audit summary: %d events, %s", action, item.EventCount, item.Status)
			}
		}
	}
	title := "自定义标题"
	for _, actor := range []*auth.User{other, admin} {
		if err := service.UpdateConversation(ctx, actor, conversation.ID, aichat.ConversationUpdate{Title: &title}); err == nil {
			t.Fatal("another user renamed the conversation")
		}
	}
	empty := " "
	if err := service.UpdateConversation(ctx, owner, conversation.ID, aichat.ConversationUpdate{Title: &empty}); err == nil {
		t.Fatal("empty title accepted")
	}
	if err := service.UpdateConversation(ctx, owner, conversation.ID, aichat.ConversationUpdate{Title: &title}); err != nil {
		t.Fatal(err)
	}
	archived := true
	if err := service.UpdateConversation(ctx, owner, conversation.ID, aichat.ConversationUpdate{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	items, err := service.Conversations(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatal("archive remained in list", err)
	}
	history, err := service.Turns(ctx, owner, conversation.ID)
	if err != nil || len(history) != 2 {
		t.Fatal("archive deleted history", err)
	}
	if _, err := service.Start(ctx, owner, token, conversation.ID, "archived"); err == nil {
		t.Fatal("archived conversation generated")
	}
	archived = false
	if err := service.UpdateConversation(ctx, owner, conversation.ID, aichat.ConversationUpdate{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	// Keep using the original actor object after the account changes its UI language.
	if err := audit.PutLocale(ctx, owner, token, owner.ID, "en-US"); err != nil {
		t.Fatal(err)
	}
	english, err := service.Create(ctx, owner, model)
	if err != nil {
		t.Fatal(err)
	}
	const chineseQuestion = "如何整理每月的账单？"
	release = make(chan struct{})
	releases <- release
	run(english.ID, chineseQuestion)
	waitTitleRequest("American English", chineseQuestion)
	if err := audit.PutLocale(ctx, owner, token, owner.ID, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitTitle(english.ID, "Organizing monthly bills")
	// A manual rename wins even when the model response is already in flight.
	manual, _ := service.Create(ctx, owner, model)
	release = make(chan struct{})
	releases <- release
	const mixedQuestion = "请帮我整理 monthly bills。"
	run(manual.ID, mixedQuestion)
	waitTitleRequest("Simplified Chinese", mixedQuestion)
	if err := service.UpdateConversation(ctx, owner, manual.ID, aichat.ConversationUpdate{Title: &title}); err != nil {
		t.Fatal(err)
	}
	close(release)
	service.Close() // Cancels and joins title workers before checking final facts.
	for _, id := range []idgen.ID{conversation.ID, manual.ID} {
		item, err := service.Conversation(ctx, owner, id)
		if err != nil || item.Title != title {
			t.Fatalf("manual title lost for %d: %q, %v", id, item.Title, err)
		}
	}

	var firstTurn idgen.ID
	if err := db.QueryRow("SELECT id FROM ai_turns WHERE conversation_id=$1 ORDER BY id LIMIT 1", conversation.ID).Scan(&firstTurn); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,resource_refs) VALUES($1,$2,'protected-title','list_assets','completed',$3,'[{"kind":"host","id":"42"}]')`, ids.NewID(), firstTurn, []byte("unused fixture")); err != nil {
		t.Fatal(err)
	}
	items, err = service.Conversations(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == conversation.ID && item.Title != title {
			t.Fatal("owner lost the original title after revocation")
		}
	}
	runningID := ids.NewID()
	if _, err := db.Exec("INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES($1,$2,$3,'running','running')", runningID, manual.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	archived = true
	if err := service.UpdateConversation(ctx, owner, manual.ID, aichat.ConversationUpdate{Archived: &archived}); err != aichat.ErrBusy {
		t.Fatal("running conversation archived", err)
	}
	db.Exec("UPDATE ai_turns SET status='interrupted' WHERE id=$1", runningID)
	if err := service.Delete(ctx, owner, manual.ID); err != nil {
		t.Fatal(err)
	}
}

func TestAIConversationArchiveListAndRestore(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(981)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, adminPassword, _ := audit.CreateUserWithRole(ctx, "archive-admin", "admin")
	owner, ownerPassword, _ := audit.CreateUser(ctx, "archive-owner")
	other, otherPassword, _ := audit.CreateUser(ctx, "archive-other")
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := aichat.New(db, ids, vault, access, audit)
	defer service.Close()
	model, err := service.SaveModel(ctx, admin, 0, aichat.ModelInput{Name: "archive model", Protocol: "responses", BaseURL: "http://127.0.0.1:1", Model: "archive-model", MaxOutputTokens: 4096, CacheMode: "default", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, owner, model)
	if err != nil {
		t.Fatal(err)
	}
	archived := true
	if err := service.UpdateConversation(ctx, owner, conversation.ID, aichat.ConversationUpdate{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithAI(service).Register(router)
	login := func(user *auth.User, password string) string {
		t.Helper()
		_, token, err := audit.Authenticate(ctx, user.Username, password)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	ownerToken := login(owner, ownerPassword)
	otherToken := login(other, otherPassword)
	adminToken := login(admin, adminPassword)
	request := func(token, method, path string, input any, expected int) []aichat.Conversation {
		t.Helper()
		body, _ := json.Marshal(input)
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != expected {
			t.Fatalf("%s %s: status=%d want=%d", method, path, response.Code, expected)
		}
		var items []aichat.Conversation
		if expected == 200 {
			if err := json.Unmarshal(response.Body.Bytes(), &items); err != nil {
				t.Fatal(err)
			}
		}
		return items
	}
	listPath := "/api/ai/conversations"
	itemPath := fmt.Sprintf("%s/%d", listPath, conversation.ID)
	request("", "GET", listPath+"?archived=true", nil, 401)
	request(ownerToken, "GET", listPath+"?archived=invalid", nil, 400)
	if items := request(ownerToken, "GET", listPath, nil, 200); len(items) != 0 {
		t.Fatal("archived conversation appeared in the default list")
	}
	if items := request(ownerToken, "GET", listPath+"?archived=true", nil, 200); len(items) != 1 || items[0].ID != conversation.ID || !items[0].Archived {
		t.Fatal("owner cannot find the archived conversation", items)
	}
	for _, token := range []string{otherToken, adminToken} {
		if items := request(token, "GET", listPath+"?archived=true", nil, 200); len(items) != 0 {
			t.Fatal("archived conversation disclosed to another user")
		}
		request(token, "PATCH", itemPath, map[string]bool{"archived": false}, 404)
	}
	// Archived and active titles belong to the conversation owner.
	turnID := ids.NewID()
	if _, err := db.Exec("INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES($1,$2,$3,'archived history','completed')", turnID, conversation.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,resource_refs) VALUES($1,$2,'archive-resource','list_assets','completed',$3,'[{"kind":"host","id":"42"}]')`, ids.NewID(), turnID, []byte("unused fixture")); err != nil {
		t.Fatal(err)
	}
	if items := request(ownerToken, "GET", listPath+"?archived=true", nil, 200); len(items) != 1 || items[0].Title != conversation.Title {
		t.Fatal("archive list lost the owner's conversation title", items)
	}
	request(ownerToken, "PATCH", itemPath, map[string]bool{"archived": false}, 204)
	if items := request(ownerToken, "GET", listPath+"?archived=true", nil, 200); len(items) != 0 {
		t.Fatal("restored conversation remained archived")
	}
	if items := request(ownerToken, "GET", listPath+"?archived=false", nil, 200); len(items) != 1 || items[0].ID != conversation.ID || items[0].Archived {
		t.Fatal("restored conversation did not return to the active list", items)
	}
	var turnCount int
	if err := db.QueryRow("SELECT count(*) FROM ai_turns WHERE conversation_id=$1", conversation.ID).Scan(&turnCount); err != nil || turnCount != 1 {
		t.Fatal("restoring changed conversation history", turnCount, err)
	}
}
