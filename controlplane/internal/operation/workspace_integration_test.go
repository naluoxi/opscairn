package operation_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/proto/workspace"
)

type workspaceFixture struct {
	calls  chan workspace.Request
	online bool
}

func (n *workspaceFixture) Available() bool { return n.online }
func (n *workspaceFixture) Execute(ctx context.Context, user, conversation idgen.ID, req workspace.Request, emit func(workspace.Output)) (workspace.Result, error) {
	req.Data = append([]byte{}, req.Data...)
	n.calls <- req
	switch req.Tool {
	case "workspace_export":
		return workspace.Result{Data: []byte("fixture")}, nil
	case "workspace_execute_shell":
		emit(workspace.Output{Stream: "stdout", Text: "sample"})
		emit(workspace.Output{Stream: "stderr", Text: "diagnostic"})
		<-ctx.Done()
		return workspace.Result{Code: "workspace_cancelled", ExitCode: -1}, nil
	default:
		return workspace.Result{Value: json.RawMessage(`{"bytes":7}`)}, nil
	}
}

func TestWorkspaceExecutionAndDelivery(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := t.Context()
	n := &workspaceFixture{calls: make(chan workspace.Request, 10)}
	f.execution.WithWorkspace(n)
	f.execution.WithPersonalFileCopy(&observedPersonalCopy{entries: map[string]personalspace.Entry{"/granted": {Version: "v1", Size: 7}}})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE ai_conversations SET tool_version=$1 WHERE id=$2", operation.InlineSessionToolVersion, f.conversation)
	call := func(name, args string, emit func(operation.ApprovalView) error) (operation.ExecutionOutcome, error) {
		t.Helper()
		id := f.ids.NewID()
		exec("INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments) VALUES($1,$2,$3,$4,'running',$5)", id, f.turn, fmt.Sprint(id), name, f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", id), []byte(args)))
		return f.execution.Execute(ctx, f.actor, f.token, f.conversation, id, name, json.RawMessage(args), emit)
	}
	if _, err := call("workspace_list", "{}", nil); operation.ExecutionErrorCode(err) != "workspace_unavailable" {
		t.Fatal(err)
	}
	n.online = true
	for _, args := range []string{`{"path":"../escape"}`, `{"path":"/etc"}`, `{"session_id":"1"}`, `{"workspace_id":"other"}`, `{"path":"safe","path":"unsafe"}`, `{"path":null}`} {
		if _, err := call("workspace_list", args, nil); err == nil {
			t.Fatal("invalid request accepted", args)
		}
	}
	imp := `{"path":"sample","space_path":"/granted","description":"import","reason":"test"}`
	if _, err := call("workspace_import", imp, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("guessed personal path", err)
	}
	if len(n.calls) != 0 {
		t.Fatal("invalid request reached sandbox")
	}
	exec("INSERT INTO ai_personal_file_grants(conversation_id,path,version,directory) VALUES($1,'/granted','v1',false)", f.conversation)
	out, err := call("workspace_import", imp, nil)
	if err != nil || out.Failed || string((<-n.calls).Data) != "fixture" {
		t.Fatalf("import %v %s", err, out.Data)
	}
	edit := `{"path":"sample","description":"replace","reason":"test","old_string":"fixture","new_string":"changed","replace_all":false}`
	if _, err := call("workspace_edit_file", strings.Replace(edit, "false", "true", 1), nil); err == nil {
		t.Fatal("unsupported replace-all was accepted")
	}
	out, err = call("workspace_edit_file", edit, nil)
	if err != nil || out.Failed {
		t.Fatalf("edit %v %s", err, out.Data)
	}
	if req := <-n.calls; req.OldText != "fixture" || req.NewText != "changed" {
		t.Fatal("lost edit arguments")
	}
	out, err = call("workspace_export", `{"path":"report.csv","description":"export","reason":"test"}`, nil)
	var exported struct {
		Attachment struct {
			ID   idgen.ID `json:"id"`
			Name string   `json:"name"`
		} `json:"attachment"`
	}
	if err != nil || out.Failed || json.Unmarshal(out.Data, &exported) != nil || exported.Attachment.ID <= 0 {
		t.Fatalf("export %v %s", err, out.Data)
	}
	<-n.calls
	file := exported.Attachment.ID
	name, raw, err := f.execution.WorkspaceDownload(ctx, f.actor, f.token, f.conversation, file)
	if err != nil || name != "report.csv" || string(raw) != "fixture" {
		t.Fatal("download", err)
	}
	if _, _, err = f.execution.WorkspaceDownload(ctx, f.actor, f.token, f.conversation+1, file); err == nil {
		t.Fatal("cross-chat attachment")
	}
	if _, _, err = f.execution.WorkspaceDownload(ctx, f.admin, f.token, f.conversation, file); err == nil {
		t.Fatal("cross-user download")
	}
	out, err = call("workspace_import", fmt.Sprintf(`{"attachment_id":"%d","path":"copy","description":"restore","reason":"test"}`, file), nil)
	if err != nil || out.Failed || string((<-n.calls).Data) != "fixture" {
		t.Fatalf("attachment %v %s", err, out.Data)
	}
	if f.reviewer.calls.Load() < 3 {
		t.Fatal("skipped review")
	}
	// A zero-width joiner is valid in a workspace path, but not in the
	// download name. Legacy attachment rows must get the same fallback.
	out, err = call("workspace_export", `{"path":"👩‍💻.csv","description":"export","reason":"test"}`, nil)
	if err != nil || out.Failed || json.Unmarshal(out.Data, &exported) != nil || exported.Attachment.ID == file {
		t.Fatalf("emoji export %v %s", err, out.Data)
	}
	<-n.calls
	emojiFile := exported.Attachment.ID
	wantName := fmt.Sprintf("workspace-%d.csv", emojiFile)
	if exported.Attachment.Name != wantName {
		t.Fatalf("attachment name %q, want %q", exported.Attachment.Name, wantName)
	}
	exec("UPDATE ai_workspace_files SET name=$1 WHERE id=$2", "👩‍💻.csv", emojiFile)
	name, raw, err = f.execution.WorkspaceDownload(ctx, f.actor, f.token, f.conversation, emojiFile)
	if err != nil || name != wantName || string(raw) != "fixture" {
		t.Fatalf("legacy download %q: %v", name, err)
	}
	exec("DELETE FROM ai_workspace_files WHERE id=$1", emojiFile)

	// The budget includes every retained chat of this user. Seed only size
	// metadata in this fixture so the test does not allocate a 32 MiB blob.
	exec(`INSERT INTO ai_workspace_files(id,conversation_id,name,size_bytes,encrypted_data)
	SELECT i,$1,'fixture',2097152,'fixture' FROM generate_series(1,16) i`, f.conversation)
	out, err = call("workspace_export", `{"path":"tiny","description":"export","reason":"test"}`, nil)
	if err != nil || !out.Failed || !strings.Contains(string(out.Data), "workspace_attachment_limit") {
		t.Fatalf("aggregate limit %v %s", err, out.Data)
	}
	<-n.calls
	exec("UPDATE ai_workspace_files SET size_bytes=0 WHERE id BETWEEN 1 AND 16")
	exec(`INSERT INTO ai_workspace_files(id,conversation_id,name,size_bytes,encrypted_data)
	SELECT i,$1,'fixture',0,'fixture' FROM generate_series(17,255) i`, f.conversation)
	out, err = call("workspace_export", `{"path":"tiny","description":"export","reason":"test"}`, nil)
	if err != nil || !out.Failed || !strings.Contains(string(out.Data), "workspace_attachment_limit") {
		t.Fatalf("file count limit %v %s", err, out.Data)
	}
	<-n.calls

	if err = f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	approve := func(v operation.ApprovalView) error {
		if v.Request.Transport != "workspace" || v.Action != "workspace_execute_shell" || v.Decision != "pending" {
			return errors.New("incorrect approval")
		}
		if f.execution.Decide(ctx, f.actor, f.token, f.conversation, v.ID, "other", true) == nil {
			return errors.New("approved different digest")
		}
		return f.execution.Decide(ctx, f.actor, f.token, f.conversation, v.ID, v.Digest, true)
	}
	out, err = call("workspace_execute_shell", `{"command":"sleep 5","description":"wait","reason":"test","background":true}`, approve)
	var started struct {
		ID idgen.ID `json:"execution_id"`
	}
	if err != nil || out.Failed || json.Unmarshal(out.Data, &started) != nil || started.ID == 0 {
		t.Fatalf("shell %v %s", err, out.Data)
	}
	select {
	case <-n.calls:
	case <-time.After(3 * time.Second):
		t.Fatal("shell did not start")
	}
	if err = f.execution.CancelBackgroundShell(ctx, f.actor, f.token, f.conversation, started.ID); err != nil {
		t.Fatal(err)
	}
	out, err = call("get_execution_output", fmt.Sprintf(`{"execution_id":"%d"}`, started.ID), nil)
	if err != nil || !out.Failed || !strings.Contains(string(out.Data), "cancelled") || !strings.Contains(string(out.Data), "diagnostic") {
		t.Fatalf("cancellation %v %s", err, out.Data)
	}
}

func TestWorkspaceNodeEnrollmentAndSettings(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := t.Context()
	if _, err := pki.LoadOrCreateCA(ctx, f.db); err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(f.db, time.Hour, 4, f.ids)
	node := sandboxapi.New(f.db, audit, pki.NewAuthorityManager(f.db, audit), f.settings)
	if _, _, err := node.Registration(ctx, f.actor); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user registered a sandbox")
	}
	if _, err := node.Configure(ctx, f.admin, workspace.DefaultConfig(), 1); err == nil {
		t.Fatal("settings before registration")
	}
	token, _, err := node.Registration(ctx, f.admin)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	in := workspace.Enrollment{Token: token, PublicKey: pub}
	if _, err = node.Enroll(ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err = node.Enroll(ctx, in); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("token reuse")
	}
	in.Token, _, err = node.Registration(ctx, f.admin)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	different, _ := x509.MarshalPKIXPublicKey(&other.PublicKey)
	if _, err = node.Enroll(ctx, workspace.Enrollment{Token: in.Token, PublicKey: different}); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("rebound storage")
	}
	if _, err = node.Enroll(ctx, in); err != nil {
		t.Fatal("renewal", err)
	}
	cfg := workspace.DefaultConfig()
	cfg.TotalDiskGiB = 2
	if _, err = node.Configure(ctx, f.admin, cfg, 1); err == nil {
		t.Fatal("invalid budget")
	}
	cfg.DiskGiB = 1
	got, err := node.Configure(ctx, f.admin, cfg, 1)
	if err != nil || got.Config != cfg || !got.Registered || got.Online || node.Available() ||
		got.ConfigRevision != 2 || got.AppliedRevision != nil || got.AppliedConfig != nil {
		t.Fatal("offline configuration", got, err)
	}
	draft := cfg
	draft.RetentionDays = 1
	if _, err = node.Configure(ctx, f.admin, draft, 1); !errors.Is(err, systemsettings.ErrConflict) {
		t.Fatal("stale update", err)
	}
	if _, err = node.Configure(ctx, f.admin, draft, 0); !errors.Is(err, systemsettings.ErrInvalid) {
		t.Fatal("missing revision", err)
	}
	if status, err := node.Status(ctx, f.admin); err != nil || status.Config != cfg || status.ConfigRevision != 2 {
		t.Fatal("stale draft replaced retention policy", status, err)
	}
}
