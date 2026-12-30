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
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

func TestLibraryWithoutSandbox(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(987)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, pw, _ := audit.CreateUserWithRole(ctx, "lib-admin", "admin")
	_, adminToken, _ := audit.Authenticate(ctx, admin.Username, pw)
	user, pw, _ := audit.CreateUser(ctx, "lib-owner")
	_, token, _ := audit.Authenticate(ctx, user.Username, pw)
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	root := t.TempDir()
	lib := ailibrary.New(db, ids, vault, root)
	chat := aichat.New(db, ids, vault, access, audit).WithLibrary(lib)
	defer chat.Close()
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithAI(chat).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	call := func(login, method, suffix, body string, status int) []byte {
		t.Helper()
		req, _ := http.NewRequest(method, server.URL+"/api/ai/library"+suffix, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if strings.HasPrefix(suffix, "?name=") {
			req.Header.Set("Content-Type", "application/octet-stream")
		}
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: login})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s got %d, want %d: %.200s %v", method, suffix, resp.StatusCode, status, data, err)
		}
		return data
	}
	call(token, "GET", "/settings", "", 403)
	settings := `{"max_bytes":2097152,"quota_bytes":2097152,"retention_days":0}`
	call(token, "PUT", "/settings", settings, 403)
	call(adminToken, "PUT", "/settings", settings, 200)
	call(token, "POST", "?name=bad%2Fname", "test", 400)
	call(token, "POST", "?name=too-big", strings.Repeat("a", 2<<20+1), 413)
	upload := func(name, content string) ailibrary.File {
		t.Helper()
		var f ailibrary.File
		if err := json.Unmarshal(call(token, "POST", "?name="+name, content, 200), &f); err != nil || f.ID == 0 {
			t.Fatal("upload", err)
		}
		return f
	}
	small := upload("file.conf", strings.Repeat("a", 16380)+"TAIL")
	large := upload("big.log", strings.Repeat("b", 2047)+"喵"+strings.Repeat("z", 1<<20))
	binary := upload("binary.dat", "\x00binary-marker")
	call(token, "POST", "?name=quota", strings.Repeat("a", 1<<20), 409)
	path := fmt.Sprint("/", small.ID)
	call(adminToken, "GET", path, "", 404)
	call(adminToken, "POST", "/delete", fmt.Sprintf(`{"ids":["%d"]}`, small.ID), 404)
	if !bytes.HasSuffix(call(token, "GET", path, "", 200), []byte("TAIL")) {
		t.Fatal("download changed")
	}
	var list ailibrary.Page
	if err := json.Unmarshal(call(token, "GET", "?q=CONF&source=upload", "", 200), &list); err != nil || len(list.Items) != 1 || list.Total != 1 || list.Used != small.Size+large.Size+binary.Size {
		t.Fatal("search", list.Total, list.Used, err)
	}
	requests := make(chan string, 3)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		requests <- string(data)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1200,"output_tokens":1}}}`+"\n\n")
	}))
	defer provider.Close()
	peer := proxyfixture.Start(t, "socks5", provider.Listener.Addr().String(), "", "")
	model, err := chat.SaveModel(ctx, admin, 0, aichat.ModelInput{Name: "Library", Protocol: "responses", BaseURL: provider.URL, Model: "test", MaxOutputTokens: 4096, CacheMode: "default", Enabled: true, Proxy: &outboundproxy.Input{Type: "socks5", Address: peer.Address}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := chat.Create(ctx, user, model)
	if err != nil {
		t.Fatal(err)
	}
	b, err := chat.Create(ctx, user, model)
	if err != nil {
		t.Fatal(err)
	}
	send := func(id idgen.ID, files ...idgen.ID) string {
		t.Helper()
		run, err := chat.Start(ctx, user, token, id, "", aichat.SendOptions{LibraryIDs: files})
		if err != nil {
			t.Fatal(err)
		}
		turn := run.Execute(func(aichat.Event) error { return nil })
		if turn.Status != "completed" || len(turn.Attachments) != len(files) {
			t.Fatal(turn.Status, turn.Error)
		}
		return <-requests
	}
	raw := send(a.ID, small.ID, large.ID, binary.ID)
	if !strings.Contains(raw, "TAIL") || !strings.Contains(raw, strings.Repeat("b", 2047)) || strings.Contains(raw, "喵") || strings.Contains(raw, "binary-marker") || !strings.Contains(raw, fmt.Sprint(binary.ID)) {
		t.Fatal("model content limits")
	}
	if _, err := lib.Stat(ctx, user.ID, b.ID, small.ID); err == nil {
		t.Fatal("unsolicited cross-chat read")
	}
	send(b.ID, small.ID)
	if err = chat.Delete(ctx, user, a.ID); err != nil {
		t.Fatal(err)
	}
	call(token, "GET", path, "", 200)
	call(token, "GET", fmt.Sprint("/", large.ID), "", 404)
	call(token, "POST", "/delete", fmt.Sprintf(`{"ids":["%d"]}`, small.ID), 200)
	turns, err := chat.Turns(ctx, user, b.ID)
	if err != nil || len(turns) != 1 || len(turns[0].Attachments) != 1 || !turns[0].Attachments[0].Deleted {
		t.Fatal("no placeholder", err)
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatal("orphaned ciphertext", err, len(files))
	}
	exp := upload("expires.txt", "content")
	if _, err = db.Exec("UPDATE ai_library_files SET created_at=now()-interval '2 days' WHERE id=$1", exp.ID); err != nil {
		t.Fatal(err)
	}
	call(adminToken, "PUT", "/settings", strings.Replace(settings, "days\":0", "days\":1", 1), 200)
	call(token, "GET", fmt.Sprint("/", exp.ID), "", 200)
	if _, err = db.Exec("UPDATE ai_library_settings SET retention_start=now()-interval '2 days'"); err != nil {
		t.Fatal(err)
	}
	if err = lib.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	call(token, "GET", fmt.Sprint("/", exp.ID), "", 404)
}

// All requests pass the early size check before any upload can finish.
// Publication must serialize the quota check and discard the losing objects.
func TestLibraryConcurrentQuota(t *testing.T) {
	db := terminalTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ids, _ := idgen.New(981)
	audit := auth.NewService(db, time.Hour, 4, ids)
	user, _, err := audit.CreateUser(ctx, "quota-owner")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	lib := ailibrary.New(db, ids, vault, root)
	const size = 1 << 20
	if _, err = db.Exec("UPDATE ai_library_settings SET max_bytes=$1, quota_bytes=$1", size); err != nil {
		t.Fatal(err)
	}
	const count = 4
	results := make(chan error, count)
	writers := make([]*io.PipeWriter, count)
	for i := range writers {
		r, w := io.Pipe()
		writers[i] = w
		defer w.Close()
		go func() {
			defer r.Close()
			_, err := lib.SaveUpload(ctx, user.ID, "test.bin", r, size, nil)
			results <- err
		}()
	}
	// The store cannot read the first byte until after the initial quota check.
	for _, w := range writers {
		if _, err = w.Write([]byte{0}); err != nil {
			t.Fatal(err)
		}
	}
	tail := make([]byte, size-1)
	for _, w := range writers {
		go func() { _, _ = w.Write(tail); w.Close() }()
	}
	successful := 0
	for range count {
		select {
		case err := <-results:
			if err == nil {
				successful++
			} else if err != ailibrary.ErrQuota {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	files, err := os.ReadDir(root)
	if err != nil || successful != 1 || len(files) != 1 || !strings.HasSuffix(files[0].Name(), ".enc") {
		t.Fatalf("published %d; objects %v; err %v", successful, files, err)
	}
}
