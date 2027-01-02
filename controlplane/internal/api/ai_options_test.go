package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

func TestAIConversationOptionsImagesAndCompaction(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(983)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, _ := audit.CreateUserWithRole(ctx, "options-admin", "admin")
	owner, password, _ := audit.CreateUser(ctx, "options-owner")
	_, token, err := audit.Authenticate(ctx, owner.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	service := aichat.New(db, ids, vault, access, audit).WithLibrary(ailibrary.New(db, ids, vault, t.TempDir()))
	defer service.Close()
	var mu sync.Mutex
	requests := []string{}
	var summaryFailed atomic.Bool
	var oversizedSummary atomic.Bool
	var compactCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		mu.Lock()
		requests = append(requests, string(raw))
		mu.Unlock()
		summary := strings.Contains(string(raw), "You summarize conversations.")
		if summary {
			compactCalls.Add(1)
		}
		if summary && summaryFailed.Load() {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		text := "answer"
		if summary {
			text = "summary-recap: retain goal and observed facts; original images omitted"
			if oversizedSummary.Load() {
				text = strings.Repeat("Synthetic observation. ", 800)
			}
			record, _ := json.Marshal(map[string][]string{
				"decisions": {}, "exact_values": {}, "progress": {text}, "pending": {},
			})
			text = string(record)
		}
		if r.URL.Path == "/chat/completions" {
			// Model B's measured image request must exceed its later 4k window.
			input := 100
			if strings.Contains(string(raw), "image_url") {
				input = 6500
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"private-chat-thinking\",\"content\":%q},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":7}}\n\ndata: [DONE]\n\n", text, input)
		} else {
			fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"reasoning\",\"id\":\"r\",\"encrypted_content\":\"must-not-migrate\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"visible-thought\"}]},{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}],\"usage\":{\"input_tokens\":100,\"output_tokens\":7}}}\n\n", text, text)
		}
	}))
	defer provider.Close()
	config := aichat.ModelInput{Name: "A", Protocol: "responses", BaseURL: provider.URL, Model: "test-A", MaxOutputTokens: 393216, CacheMode: "default", Enabled: true, SupportsImages: true}
	peerA := proxyfixture.Start(t, "socks5", provider.Listener.Addr().String(), "", "")
	peerB := proxyfixture.Start(t, "socks5", provider.Listener.Addr().String(), "fixture-user", "synthetic-only")
	config.Proxy = &outboundproxy.Input{Type: "socks5", Address: peerA.Address}
	a, err := service.SaveModel(ctx, admin, 0, config)
	if err != nil {
		t.Fatal(err)
	}
	config.Name, config.Model, config.Protocol, config.EffortFormat = "B", "test-B", "chat-completions", "numeric"
	passwordB := "synthetic-only"
	config.Proxy = &outboundproxy.Input{Type: "socks5", Address: peerB.Address, Username: "fixture-user", Password: &passwordB}
	b, err := service.SaveModel(ctx, admin, 0, config)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.Create(ctx, owner, a)
	if err != nil {
		t.Fatal(err)
	}
	picture := image.NewRGBA(image.Rect(0, 0, 2048, 2048))
	picture.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buffer bytes.Buffer
	png.Encode(&buffer, picture)
	imageData := aichat.Image{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(buffer.Bytes())}
	run, err := service.Start(ctx, owner, token, conversation.ID, "image question", aichat.SendOptions{Images: []aichat.Image{imageData}})
	if err != nil {
		t.Fatal(err)
	}
	turn := run.Execute(func(aichat.Event) error { return nil })
	if turn.Status != "completed" {
		t.Fatal(turn.Status, turn.Error)
	}
	if peerA.Accepted.Load() != 1 || peerB.Accepted.Load() != 0 {
		t.Fatal("model A took the wrong route")
	}
	// Simulate a mixed historical record from before providers had distinct
	// display handling. Preserve only the explicitly marked public segment.
	if _, err := db.Exec(`UPDATE ai_turns SET reasoning_summary='legacy-private',
segments=segments || '[{"type":"reasoning","text":"legacy-private"}]'::jsonb WHERE id=$1`, turn.ID); err != nil {
		t.Fatal(err)
	}
	history, err := service.Turns(ctx, owner, conversation.ID)
	if err != nil || len(history) != 1 || len(history[0].Images) != 1 || history[0].Images[0].Data != "" || len(history[0].Segments) == 0 {
		t.Fatal("image/history view", err)
	}
	visible, _ := json.Marshal(history)
	if history[0].ReasoningSummary != "visible-thought" || bytes.Contains(visible, []byte("legacy-private")) {
		t.Fatal("historical reasoning projection returned unattributed text")
	}
	imageID := history[0].Images[0].ID
	if _, _, err := service.Image(ctx, admin, imageID); err == nil {
		t.Fatal("admin read another user's image")
	}
	_, raw, err := service.Image(ctx, owner, imageID)
	if err != nil || !bytes.Equal(raw, buffer.Bytes()) {
		t.Fatal("image read", err)
	}
	var stored []byte
	if err := db.QueryRow("SELECT wrapped_key FROM ai_library_files WHERE id=$1", imageID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(stored, buffer.Bytes()) {
		t.Fatal("plaintext image stored")
	}
	effort := "37"
	run, err = service.Start(ctx, owner, token, conversation.ID, "switch", aichat.SendOptions{ModelID: b, Reasoning: &effort})
	if err != nil {
		t.Fatal(err)
	}
	turn = run.Execute(func(e aichat.Event) error {
		raw, _ := json.Marshal(e)
		if bytes.Contains(raw, []byte("private-chat-thinking")) {
			t.Error("private chat thinking reached live or terminal events")
		}
		return nil
	})
	if turn.Status != "completed" {
		t.Fatal(turn.Error)
	}
	var summary, segments string
	if err := db.QueryRow("SELECT reasoning_summary,segments::text FROM ai_turns WHERE id=$1", turn.ID).Scan(&summary, &segments); err != nil {
		t.Fatal(err)
	}
	if summary != "" || strings.Contains(segments, "private-chat-thinking") {
		t.Fatal("private chat thinking persisted as public display data")
	}
	mu.Lock()
	switched := requests[len(requests)-1]
	mu.Unlock()
	if strings.Contains(switched, "must-not-migrate") || strings.Contains(switched, "legacy-private") || !strings.Contains(switched, "visible-thought") || !strings.Contains(switched, `"reasoning_effort":37`) || !strings.Contains(switched, "image_url") {
		t.Fatal("portable history or numeric effort incorrect")
	}
	if peerA.Accepted.Load() != 1 || peerB.Authenticated.Load() != 1 {
		t.Fatal("model switch did not select model B's route")
	}
	config.MaxContextTokens, config.MaxOutputTokens = 4000, 512
	if _, err := service.SaveModel(ctx, admin, b, config); err != nil {
		t.Fatal(err)
	}
	run, err = service.Start(ctx, owner, token, conversation.ID, "continue", aichat.SendOptions{ModelID: b, Reasoning: &effort})
	if err != nil {
		t.Fatal(err)
	}
	events := []string{}
	turn = run.Execute(func(e aichat.Event) error {
		if e.Type != "cache_usage" {
			events = append(events, e.Type)
		}
		return nil
	})
	if turn.Status != "completed" || !turn.Usage.Compacted || compactCalls.Load() != 1 || !strings.Contains(strings.Join(events, ","), "compacting,compacted") {
		t.Fatal("compaction failed", turn.Error, events)
	}
	if peerA.Accepted.Load() != 1 || peerB.Authenticated.Load() != 3 {
		t.Fatal("compaction and normal continuation must both use model B's proxy")
	}
	mu.Lock()
	summaryRequest := requests[len(requests)-2]
	mu.Unlock()
	if !strings.Contains(summaryRequest, `"reasoning_effort":37`) || strings.Contains(summaryRequest, `"tools":`) {
		t.Fatal("compaction lost the conversation effort or offered tools")
	}
	var checkpoints int
	db.QueryRow("SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1", conversation.ID).Scan(&checkpoints)
	if checkpoints != 1 {
		t.Fatal("checkpoint not persisted")
	}
	history, err = service.Turns(ctx, owner, conversation.ID)
	if err != nil || len(history) != 3 || len(history[0].Images) != 1 {
		t.Fatal("original history lost")
	}
	if len(history[2].Segments) < 2 || history[2].Segments[0].Type != "compacted" || history[2].Segments[1].Type != "text" {
		t.Fatal("completed compaction was not restored before the continued answer")
	}
	config.SupportsImages = false
	c, err := service.SaveModel(ctx, admin, 0, config)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := service.Create(ctx, owner, c)
	if _, err := service.Start(ctx, owner, token, fresh.ID, "", aichat.SendOptions{Images: []aichat.Image{imageData}}); err == nil {
		t.Fatal("vision gate bypassed")
	}
	imageData.MediaType = "image/jpeg"
	if _, err := service.Start(ctx, owner, token, conversation.ID, "bad image", aichat.SendOptions{ModelID: b, Images: []aichat.Image{imageData}}); err == nil {
		t.Fatal("spoofed image type accepted")
	}
	if err := service.SetModelEnabled(ctx, owner, b, false); err == nil {
		t.Fatal("nonadmin toggled model")
	}
	if err := service.SetModelEnabled(ctx, admin, b, false); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Start(ctx, owner, token, conversation.ID, "disabled", aichat.SendOptions{ModelID: b}); err == nil {
		t.Fatal("disabled model accepted")
	}
	// Failed compaction must not proceed to normal generation or replace history.
	if err := service.SetModelEnabled(ctx, admin, b, true); err != nil {
		t.Fatal(err)
	}
	huge, _ := service.Create(ctx, owner, b)
	// Seed one completed turn with a large actual usage report; not a remote operation.
	_, err = db.Exec("INSERT INTO ai_turns(id,conversation_id,user_id,input,output,status,usage,model_id,model_version,encrypted_native) SELECT $1,$2,$3,'large prior context','previous','completed','{\"context_tokens\":3950}',id,version,$4 FROM ai_models WHERE id=$5", ids.NewID(), huge.ID, owner.ID, vault.Seal("unused", []byte("unused")), b)
	if err != nil {
		t.Fatal(err)
	}
	// Use a changed version so corrupted fixture-native isn't replayed; visible
	// fields suffice for portable conversion and never decrypt with wrong AAD.
	// Replace fixture with proper turn AAD first.
	var seeded idgen.ID
	db.QueryRow("SELECT id FROM ai_turns WHERE conversation_id=$1", huge.ID).Scan(&seeded)
	native := vault.Seal(fmt.Sprintf("ai-turn:%d", seeded), []byte(`{"role":"assistant","content":"previous"}`))
	db.Exec("UPDATE ai_turns SET encrypted_native=$2 WHERE id=$1", seeded, native)
	summaryFailed.Store(true)
	run, err = service.Start(ctx, owner, token, huge.ID, "next", aichat.SendOptions{ModelID: b})
	if err != nil {
		t.Fatal(err)
	}
	turn = run.Execute(func(aichat.Event) error { return nil })
	if turn.Status != "failed" {
		t.Fatal("failed summary continued")
	}
	db.QueryRow("SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1", huge.ID).Scan(&checkpoints)
	if checkpoints != 0 {
		t.Fatal("failed checkpoint persisted")
	}
	// Even a valid provider response cannot replace history if the resulting
	// request would still exceed the threshold.
	summaryFailed.Store(false)
	oversizedSummary.Store(true)
	if _, err := db.Exec("UPDATE ai_turns SET input=$2 WHERE id=$1", seeded, strings.Repeat("Historical observation. ", 800)); err != nil {
		t.Fatal(err)
	}
	run, err = service.Start(ctx, owner, token, huge.ID, "next", aichat.SendOptions{ModelID: b})
	if err != nil {
		t.Fatal(err)
	}
	beforeOversize := compactCalls.Load()
	turn = run.Execute(func(e aichat.Event) error {
		if e.Type == "compacted" {
			t.Error("oversized compaction reported success")
		}
		return nil
	})
	if turn.Status != "failed" || turn.ErrorCode != "compacted_context_limit" || !strings.Contains(turn.Error, "压缩后仍接近上下文上限") || turn.Usage.Compacted || compactCalls.Load() != beforeOversize+1 {
		t.Fatal("oversized summary was accepted or retried", turn.Status, turn.Error)
	}
	if turn.Usage.ContextTokens != 0 || turn.Usage.ModelRequests != 1 || turn.Usage.InputTokens != 100 {
		t.Fatal("summary billing or chat context usage reported incorrectly", turn.Usage)
	}
	if err := db.QueryRow("SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1", huge.ID).Scan(&checkpoints); err != nil || checkpoints != 0 {
		t.Fatal("oversized summary replaced history", checkpoints, err)
	}
	if err := service.Delete(ctx, owner, conversation.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Image(ctx, owner, imageID); err == nil {
		t.Fatal("image survived conversation deletion")
	}
	// Both model registrations target this one origin. Take only B's proxy
	// offline, then check the actual turn error and the origin's request count.
	requestCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(requests)
	}
	freshTurn := func(model idgen.ID) aichat.Turn {
		t.Helper()
		thread, err := service.Create(ctx, owner, model)
		if err != nil {
			t.Fatal(err)
		}
		run, err := service.Start(ctx, owner, token, thread.ID, "route check")
		if err != nil {
			t.Fatal(err)
		}
		return run.Execute(func(aichat.Event) error { return nil })
	}
	before := requestCount()
	peerB.Close()
	if stopped := freshTurn(b); stopped.Status != "failed" || stopped.ErrorCode != "model_proxy_failed" || stopped.Error != outboundproxy.ErrRoute.Error() || requestCount() != before {
		t.Fatal("unavailable model proxy reached origin or lost the public error")
	}
	if healthy := freshTurn(a); healthy.Status != "completed" || requestCount() != before+1 || peerA.Accepted.Load() != 2 {
		t.Fatal("another model at the same URL was affected by the outage")
	}

}
