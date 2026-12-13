package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestInlineAgentFileReadBindsEditToItsSession(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("requires a local root Linux Agent with host-management-v1 and a shared fixture directory")
	}
	app := newExecutionApp(t, false)
	ctx := context.Background()
	actor, err := app.fixture.auth.ResolveSession(ctx, app.token)
	if err != nil {
		t.Fatal(err)
	}
	var conversation aichat.Conversation
	if err := json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &conversation); err != nil {
		t.Fatal(err)
	}
	var host idgen.ID
	if err := app.fixture.db.QueryRow("SELECT host_id FROM agents WHERE id=$1", app.fixture.agentID).Scan(&host); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(app.directory, ".env.example")
	const prefix = "\ufeffrequire_password=false\r\nDB_PASSWORD=${DB_PASSWORD}\r\n"
	const before = prefix + "TOKEN=fixture-old\r\n"
	const after = prefix + "TOKEN=fixture-new\r\n"
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	var approvals int
	call := func(action string, request operation.ExecutionRequest) (operation.ExecutionOutcome, error) {
		request.Description, request.Reason = "Inspect test file", "Check TOKEN=fixture-old"
		raw, _ := json.Marshal(request)
		return app.execution.Execute(ctx, actor, app.token, conversation.ID, 0, action, raw, func(view operation.ApprovalView) error {
			if view.Decision == "pending" {
				if action != "edit_file" || view.FileDiff == nil || view.FileDiff.Before != before || view.FileDiff.After != after {
					t.Fatal("unexpected approval or altered file diff")
				}
				approvals++
				return app.execution.Decide(ctx, actor, app.token, conversation.ID, view.ID, view.Digest, true)
			}
			return nil
		})
	}
	read := func() (idgen.ID, idgen.ID) {
		t.Helper()
		out, err := call("read_file", operation.ExecutionRequest{HostID: host, CWD: app.directory, Path: path})
		var data struct {
			Session  operation.ExecutionSessionView
			Snapshot idgen.ID `json:"snapshot_id"`
			Content  string
		}
		if err != nil || out.Failed || json.Unmarshal(out.Data, &data) != nil || data.Session.ID == 0 || data.Snapshot == 0 || data.Content != before {
			t.Fatal("first Read did not return its session and snapshot", string(out.Data), err)
		}
		return data.Session.ID, data.Snapshot
	}
	session, baseline := read()
	other, _ := read()
	if other == session {
		t.Fatal("two explicit first reads shared an implicit session")
	}
	old, replacement := "TOKEN=fixture-old", "TOKEN=fixture-new"
	edit := operation.ExecutionRequest{SessionID: other, SnapshotID: baseline, OldString: &old, NewString: &replacement}
	if _, err := call("edit_file", edit); operation.ExecutionErrorCode(err) != "file_snapshot_invalid" {
		t.Fatal("a different session used the snapshot", err)
	}
	edit.SessionID = session
	out, err := call("edit_file", edit)
	if err != nil || out.Failed || approvals != 1 {
		t.Fatal("bound edit failed", string(out.Data), approvals, err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != after {
		t.Fatal("file edit did not reach the original file", err)
	}
	if _, err := app.fixture.db.Exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", actor.ID, host); err != nil {
		t.Fatal(err)
	}
	for _, request := range []operation.ExecutionRequest{
		{SessionID: session, Path: path},
		{HostID: host, CWD: app.directory, Path: path},
	} {
		if _, err := call("read_file", request); !errors.Is(err, authz.ErrDenied) && !errors.Is(err, authz.ErrNotFound) {
			t.Fatal("revoked host allowed a file read", err)
		}
	}
}
