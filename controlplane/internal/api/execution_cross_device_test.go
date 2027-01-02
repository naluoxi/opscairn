package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionCrossDevice(t *testing.T) {
	app := newExecutionApp(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	actor, peer, err := app.fixture.auth.Authenticate(ctx, app.username, app.password)
	if err != nil || peer == app.token {
		t.Fatal("independent login", err)
	}
	var c aichat.Conversation
	if err := json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &c); err != nil {
		t.Fatal(err)
	}
	defer app.execution.ObserveConversation(actor, c.ID, peer)()
	run := func(token, approver string, req operation.ExecutionRequest) (idgen.ID, idgen.ID) {
		t.Helper()
		req.Description = "Cross-device test"
		req.Reason = "Validate original shell"
		raw, _ := json.Marshal(req)
		out, err := app.execution.Execute(ctx, actor, token, c.ID, 0, "execute_shell", raw, func(v operation.ApprovalView) error {
			if v.Decision == "pending" {
				return app.execution.Decide(ctx, actor, approver, c.ID, v.ID, v.Digest, true)
			}
			return nil
		})
		var result struct {
			Session operation.ExecutionSessionView `json:"session"`
			ID      idgen.ID                       `json:"execution_id"`
			Running bool                           `json:"running"`
		}
		if err != nil || out.Failed || json.Unmarshal(out.Data, &result) != nil || result.Session.ID == 0 || result.Running != req.Background {
			t.Fatalf("shell: %s %v", out.Data, err)
		}
		return result.Session.ID, result.ID
	}
	sid, _ := run(app.token, peer, operation.ExecutionRequest{HostID: app.host, Transport: "agent", CWD: app.directory, Command: "cd child && OC_CROSS=retained"})
	same, id := run(peer, app.token, operation.ExecutionRequest{SessionID: sid, Background: true, Command: `printf '%s:%s\n' "$OC_CROSS" "$PWD"; sleep 20`})
	if same != sid || id == 0 {
		t.Fatal("lost session")
	}
	wait := false
	raw, _ := json.Marshal(operation.ExecutionRequest{ExecutionID: id, Wait: &wait})
	read := func(token string, conversation idgen.ID) (string, error) {
		check, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		out, err := app.execution.Execute(check, actor, token, conversation, 0, "get_execution_output", raw, nil)
		return string(out.Data), err
	}
	if _, err := read(app.token, c.ID+1); err == nil {
		t.Fatal("other conversation read job")
	}
	waitTerminal(t, func() bool {
		data, err := read(app.token, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(data, "retained:"+app.directory+"/child") && strings.Contains(data, `"running":true`)
	})
	unregister := app.execution.ObserveConversation(actor, c.ID, app.token)
	defer unregister()
	if err := app.fixture.auth.RevokeSession(ctx, peer); err != nil {
		t.Fatal(err)
	}
	if _, err := read(peer, c.ID); err == nil {
		t.Fatal("revoked login read job")
	}
	time.Sleep(2500 * time.Millisecond)
	if data, err := read(app.token, c.ID); err != nil || !strings.Contains(data, `"running":true`) {
		t.Fatalf("lost task %s %v", data, err)
	}
	if err := app.execution.CancelBackgroundShell(ctx, actor, app.token, c.ID, id); err != nil {
		t.Fatal(err)
	}
}
