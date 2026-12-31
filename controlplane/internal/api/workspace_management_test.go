package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

type workspaceFixture struct {
	retirementFixture
	node                    *sandboxapi.Service
	router                  *gin.Engine
	adminLogin, memberLogin string
}

func managementFixture(t *testing.T) workspaceFixture {
	t.Helper()
	f := newRetirementFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ids, err := idgen.New(987)
	must(err)
	audit := auth.NewService(f.db, time.Hour, 4, ids)
	_, admin, err := audit.Authenticate(ctx, f.admin.Username, f.adminPassword)
	must(err)
	_, member, err := audit.Authenticate(ctx, f.member.Username, f.memberPassword)
	must(err)
	settings := systemsettings.New(f.db, audit)
	node := sandboxapi.New(f.db, audit, f.service.Authorities(), settings)
	access := authz.NewService(f.db, audit, ids)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	must(err)
	ai := aichat.New(f.db, ids, vault, access, audit)
	t.Cleanup(ai.Close)
	router := gin.New()
	must(NewServer(f.metrics, time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).
		WithAI(ai).WithSettings(settings).WithSandbox(node, ":53922").Register(router))
	_, err = f.db.Exec(`INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key)
 VALUES(1,'test','responses','http://127.0.0.1:1/v1','test','test',1,'default','')`)
	must(err)
	_, err = f.db.Exec("INSERT INTO ai_conversations(id,user_id,model_id,model_version,title) VALUES(8,$1,1,1,'private'),(2034806117640567808,$2,1,1,'sample')", f.member.ID, f.admin.ID)
	must(err)
	return workspaceFixture{f, node, router, admin, member}
}

func (f workspaceFixture) request(t *testing.T, actor, method, url string, body any, guard string, want int) []byte {
	t.Helper()
	data, _ := json.Marshal(body)
	req := httptest.NewRequestWithContext(t.Context(), method, url, bytes.NewReader(data))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: actor})
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	if guard != "" {
		req.Header.Set("X-Confirm-Workspace", guard)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s expected %d got %d", method, url, want, rec.Code)
	}
	return rec.Body.Bytes()
}

func TestWorkspaceManagementAuthorization(t *testing.T) {
	f := managementFixture(t)
	const chat = "/api/ai/conversations/8"
	const settings = "/api/settings/ai-workspace/volumes"
	// A real conversation ID exceeds the range of PostgreSQL integer.
	f.request(t, f.adminLogin, "GET", "/api/ai/conversations/2034806117640567808/workspace", nil, "", 200)
	f.request(t, f.memberLogin, "GET", settings, nil, "", 403)
	f.request(t, f.adminLogin, "GET", chat+"/workspace", nil, "", 404)
	if got := string(f.request(t, f.memberLogin, "GET", chat+"/workspace", nil, "", 200)); got != "[]" {
		t.Fatal(got)
	}
	for _, action := range []string{"browse", "preview", "download", "workspace_execute_shell", "delete"} {
		_, err := f.node.Manage(context.Background(), f.admin, 8, true, sandboxapi.Management{Instance: strings.Repeat("a", 32), Action: action}, nil)
		if err != authz.ErrDenied {
			t.Fatal("admin content access", action, err)
		}
	}
	_, err := f.db.Exec("INSERT INTO ai_workspace_volumes(workspace_id,conversation_id,pin_guard) VALUES($1,8,'first')", strings.Repeat("a", 32))
	if err != nil {
		t.Fatal(err)
	}
	f.request(t, f.adminLogin, "DELETE", chat, nil, "first", 404)
	response := f.request(t, f.memberLogin, "DELETE", chat, nil, "", 409)
	if !bytes.Contains(response, []byte(`"guard":"first"`)) {
		t.Fatal("missing second confirmation")
	}
	if _, err = f.db.Exec("UPDATE ai_workspace_volumes SET pin_guard='second'"); err != nil {
		t.Fatal(err)
	}
	f.request(t, f.memberLogin, "DELETE", chat, nil, "first", 409)
	f.request(t, f.memberLogin, "DELETE", chat, nil, "second", 204)
	var detached bool
	if err = f.db.QueryRow("SELECT conversation_id IS NULL FROM ai_workspace_volumes").Scan(&detached); err != nil || !detached {
		t.Fatal("missing cleanup")
	}
}
