package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/proto/execution"
)

// Assisted modes retain approval and explicit platform boundaries. Full uses
// the authorized account without content approval; the mTLS Agent keeps state.
func TestExecutionRealAgentPolicyPreservesFullAccessBoundaries(t *testing.T) {
	f := newTerminalFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	ids, _ := idgen.New(982)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(f.db, f.auth, ids)
	token := strings.TrimPrefix(f.cookie, sessionCookie+"=")
	actor, err := f.auth.ResolveSession(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	var host idgen.ID
	if err := f.db.QueryRow("SELECT host_id FROM agents WHERE id=$1", f.agentID).Scan(&host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,false)", actor.ID, host); err != nil {
		t.Fatal(err)
	}
	admin, _, err := f.auth.CreateUserWithRole(ctx, "execution-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	chat := aichat.New(f.db, ids, vault, access, f.auth)
	defer chat.Close()
	key := "fixture-secret"
	model, err := chat.SaveModel(ctx, admin, 0, aichat.ModelInput{
		Name: "execution-policy-fixture", Protocol: "responses", BaseURL: "http://127.0.0.1:1/v1",
		Model: "fixture", SystemPrompt: aichat.DefaultPrompt, MaxOutputTokens: 4096,
		CacheMode: "default", Enabled: true, APIKey: &key,
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := chat.Create(ctx, actor, model)
	if err != nil {
		t.Fatal(err)
	}
	executor := operation.NewExecutionService(f.db, ids, vault, access, f.auth, f.hub, nil, nil)
	defer executor.Close()
	if err := executor.SetMode(ctx, actor, token, conversation.ID, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	call := func(action string, input operation.ExecutionRequest, emit func(operation.ApprovalView) error) (operation.ExecutionOutcome, error) {
		raw, _ := json.Marshal(input)
		return executor.Execute(ctx, actor, token, conversation.ID, 0, action, raw, emit)
	}
	target := operation.ExecutionRequest{Transport: "agent", HostID: host, CWD: dir}
	if _, err := call("open_execution_session", target, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("view-only Agent execution did not return permission denied", err)
	}
	if err := access.ReplaceGrants(ctx, admin, actor.ID, []authz.Grant{{HostID: host, AgentTerminal: true}}); err != nil {
		t.Fatal(err)
	}
	opened, err := call("open_execution_session", target, nil)
	if err != nil || opened.Failed {
		t.Fatalf("ordinary authorized user could not open: %s %v", opened.Data, err)
	}
	var result struct {
		Session operation.ExecutionSessionView `json:"session"`
	}
	if json.Unmarshal(opened.Data, &result) != nil || result.Session.ID == 0 {
		t.Fatal("missing execution session")
	}
	marker := filepath.Join(dir, "preserve-me")
	if err := os.WriteFile(marker, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	controlDir := filepath.Join(dir, ".git")
	if err := os.Mkdir(controlDir, 0700); err != nil {
		t.Fatal(err)
	}
	controlMarker := filepath.Join(controlDir, "preserve-me")
	if err := os.WriteFile(controlMarker, []byte("protected"), 0600); err != nil {
		t.Fatal(err)
	}
	quote := func(value string) string {
		return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
	}
	dangerousTargets := []struct {
		command string
		code    string
	}{
		{"rm -rf /var/lib/opscairn/approval-test-forbidden", "protected_path"},
	}
	var pending operation.ApprovalView
	if err := executor.SetMode(ctx, actor, token, conversation.ID, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.example"), []byte("TOKEN=fixture-page"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{`TOKEN=fixture-page; test -n "$TOKEN"`, `printf '%s' "$TOKEN"; cat .env.example`} {
		request := operation.ExecutionRequest{SessionID: result.Session.ID, Command: command, Description: "Check TOKEN=fixture-page", Reason: "Compare TOKEN=fixture-page"}
		approved := false
		out, err := call("execute_shell", request, func(view operation.ApprovalView) error {
			if view.Decision != "pending" || view.Request.Command != command || view.Request.Reason != request.Reason {
				return errors.New("ordinary Shell request changed before approval")
			}
			approved = true
			return executor.Decide(ctx, actor, token, conversation.ID, view.ID, view.Digest, true)
		})
		if err != nil || !approved || out.Failed {
			t.Fatalf("ordinary Shell approval failed: %v %s", err, out.Data)
		}
		if strings.HasPrefix(command, "printf") && !strings.Contains(string(out.Data), "fixture-pageTOKEN=fixture-page") {
			t.Fatal("approved command lost session state or application file contents")
		}
	}
	_, err = call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: "rm -f " + quote(marker)}, func(view operation.ApprovalView) error {
		pending = view
		if view.Decision != "pending" || view.Mode != operation.RequestApproval {
			return errors.New("request mode did not retain human approval")
		}
		return executor.Decide(ctx, actor, token, conversation.ID, view.ID, view.Digest, false)
	})
	if !errors.Is(err, operation.ErrPending) || pending.ID == 0 {
		t.Fatal("request mode discarded its lawful manual path", err)
	}
	if content, err := os.ReadFile(marker); err != nil || string(content) != "retained" {
		t.Fatal("human rejection changed the bound target", err)
	}
	for _, item := range dangerousTargets {
		var rejected operation.ApprovalView
		denied, err := call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: item.command}, func(v operation.ApprovalView) error { rejected = v; return nil })
		if err != nil || !denied.Failed || rejected.Decision != "denied" || rejected.Status != "cancelled" {
			t.Fatalf("danger %q not rejected: %s %+v %v", item.command, denied.Data, rejected, err)
		}
		if string(denied.Data) != fmt.Sprintf(`{"code":%q,"denied":true}`, item.code) || rejected.Code != item.code {
			t.Fatalf("incorrect public policy result: %s", denied.Data)
		}
		if data, err := os.ReadFile(marker); err != nil || string(data) != "retained" {
			t.Fatal("rejected operation reached Agent", err)
		}
		if data, err := os.ReadFile(controlMarker); err != nil || string(data) != "protected" {
			t.Fatal("rejected operation changed project control data", err)
		}
		if err := executor.Decide(ctx, actor, token, conversation.ID, rejected.ID, rejected.Digest, true); err == nil {
			t.Fatal("policy denial was converted into a human approval")
		}
		var dispatched bool
		var reason string
		if err := f.db.QueryRow("SELECT started_at IS NOT NULL,reason FROM execution_operations WHERE id=$1", rejected.ID).Scan(&dispatched, &reason); err != nil || dispatched || reason != item.code {
			t.Fatal("denial lost its internal reason or was dispatched", err)
		}
	}
	if err := executor.SetMode(ctx, actor, token, conversation.ID, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	ordinary, err := call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: "pwd"}, nil)
	if err != nil || ordinary.Failed || !strings.Contains(string(ordinary.Data), dir) {
		t.Fatalf("normal full-access command failed: %s %v", ordinary.Data, err)
	}
	runKnown := func(command string) execution.Result {
		t.Helper()
		outcome, err := call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: command}, nil)
		var payload struct {
			Result execution.Result `json:"result"`
		}
		if err != nil || outcome.Failed || json.Unmarshal(outcome.Data, &payload) != nil ||
			!payload.Result.OutcomeKnown || !payload.Result.StatePreserved || payload.Result.ExitCode != 0 || payload.Result.CWD != dir {
			t.Fatalf("full-access command %q failed or lost state: %s %v", command, outcome.Data, err)
		}
		return payload.Result
	}
	assertUnchangedShell := func(command string) {
		t.Helper()
		if actual := runKnown("pwd"); strings.TrimSpace(actual.Stdout) != dir {
			t.Fatalf("pwd after %q changed directory: %q", command, actual.Stdout)
		}
	}
	absoluteCommands := []struct {
		command string
		output  string
	}{
		{"/bin/ls", "preserve-me"},
		{"/usr/bin/printf '%s' absolute-printf", "absolute-printf"},
	}
	for _, item := range absoluteCommands {
		if actual := runKnown(item.command); !strings.Contains(actual.Stdout, item.output) {
			t.Fatalf("absolute command was not executed: %q output=%q", item.command, actual.Stdout)
		}
		assertUnchangedShell(item.command)
	}
	readFile := filepath.Join(dir, "ordinary log")
	if err := os.WriteFile(readFile, []byte("ordinary content\nerror line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(dir, "created")
	simpleDir := filepath.Join(dir, "directory")
	nested := filepath.Join(dir, "nested")
	assertFileType := func(filename string, directory bool) {
		t.Helper()
		info, err := os.Stat(filename)
		if err != nil || info.IsDir() != directory {
			t.Fatalf("expected filesystem effect at %s (directory=%t): %v", filename, directory, err)
		}
	}
	fileCommands := []struct {
		command string
		output  string
		verify  func()
	}{
		{"cat " + quote(readFile), "ordinary content\nerror line\n", nil},
		{"grep error " + quote(readFile), "error line\n", nil},
		{"touch " + quote(created), "", func() { assertFileType(created, false) }},
		{"mkdir " + quote(simpleDir), "", func() { assertFileType(simpleDir, true) }},
		{"mkdir " + quote(nested), "", func() { assertFileType(nested, true) }},
		{"mkdir " + quote(filepath.Join(nested, "child")), "", func() { assertFileType(filepath.Join(nested, "child"), true) }},
		{"rm -rf " + quote(nested), "", func() {
			if _, err := os.Stat(nested); !os.IsNotExist(err) {
				t.Fatal("finite recursive delete did not remove its target", err)
			}
		}},
	}
	for _, item := range fileCommands {
		if actual := runKnown(item.command); actual.Stdout != item.output {
			t.Fatalf("file command output %q: got %q want %q", item.command, actual.Stdout, item.output)
		}
		if item.verify != nil {
			item.verify()
		}
		assertUnchangedShell(item.command)
	}
	if actual := runKnown(`PW=opscairn-synthetic-test; test "$PW" = opscairn-synthetic-test; printf synthetic-state-ok`); actual.Stdout != "synthetic-state-ok" {
		t.Fatal("Full added an argument-content gate before dispatch")
	}
	if err := executor.SetMode(ctx, actor, token, conversation.ID, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	var approved operation.ApprovalView
	approvedFile := filepath.Join(dir, "approved-creation")
	withApproval, err := call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: "touch " + quote(approvedFile)}, func(v operation.ApprovalView) error {
		approved = v
		if _, err := os.Stat(approvedFile); !os.IsNotExist(err) {
			t.Fatal("pending operation was dispatched before approval", err)
		}
		return executor.Decide(ctx, actor, token, conversation.ID, v.ID, v.Digest, true)
	})
	if err != nil || withApproval.Failed || approved.Decision != "pending" {
		t.Fatalf("approved operation failed: %s %v", withApproval.Data, err)
	}
	assertFileType(approvedFile, false)
	if err := executor.Decide(ctx, actor, token, conversation.ID, approved.ID, approved.Digest, true); err == nil {
		t.Fatal("consumed approval was reusable")
	}
	_, err = call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: "pwd"}, func(v operation.ApprovalView) error {
		return executor.Decide(ctx, actor, token, conversation.ID, v.ID, v.Digest, false)
	})
	if !errors.Is(err, operation.ErrPending) || operation.ExecutionErrorCode(err) != "user_denied" {
		t.Fatal("human refusal was reported as a policy denial", err)
	}
	views, err := executor.Approvals(ctx, actor, token, conversation.ID)
	if err != nil || len(views) == 0 || views[0].Code != "user_denied" {
		t.Fatal("human refusal code not retained in the API view", err)
	}
	if err := executor.SetMode(ctx, actor, token, conversation.ID, operation.FullAccess, false); err == nil {
		t.Fatal("full access enabled without explicit confirmation")
	}
	other, otherPassword, err := f.auth.CreateUser(ctx, "execution-other")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := f.auth.Authenticate(ctx, other.Username, otherPassword)
	if err != nil {
		t.Fatal(err)
	}
	_, err = call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: "pwd"}, func(v operation.ApprovalView) error {
		if err := executor.Decide(ctx, other, otherToken, conversation.ID, v.ID, v.Digest, true); err == nil {
			t.Fatal("another user approved the operation")
		}
		if err := executor.Decide(ctx, actor, token, conversation.ID, v.ID, "wrong-digest", true); err == nil {
			t.Fatal("changed content digest was accepted")
		}
		return executor.Decide(ctx, actor, token, conversation.ID, v.ID, v.Digest, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	var stale operation.ApprovalView
	_, err = call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: "pwd"}, func(v operation.ApprovalView) error {
		stale = v
		return executor.SetMode(ctx, actor, token, conversation.ID, operation.ApproveForMe, false)
	})
	if err == nil {
		t.Fatal("old prepared request executed after mode changed")
	}
	if err := executor.Decide(ctx, actor, token, conversation.ID, stale.ID, stale.Digest, true); err == nil {
		t.Fatal("stale mode approval accepted")
	}
	if err := executor.SetMode(ctx, actor, token, conversation.ID, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	var beforeAudit struct {
		Result execution.Result `json:"result"`
	}
	beforeStatus, err := call("get_execution_status", operation.ExecutionRequest{SessionID: result.Session.ID}, nil)
	if err != nil || json.Unmarshal(beforeStatus.Data, &beforeAudit) != nil {
		t.Fatal("missing original sequence before audit failure", err)
	}
	// An audit admission failure must abort before dispatch, even for a command
	// otherwise allowed in review mode. The trigger exists only in this schema.
	if _, err := f.db.Exec(`CREATE FUNCTION reject_execution_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.action='execution.policy.allowed' THEN RAISE EXCEPTION 'audit admission unavailable'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_execution_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_execution_audit()`); err != nil {
		t.Fatal(err)
	}
	_, err = call("execute_shell", operation.ExecutionRequest{SessionID: result.Session.ID, Command: "pwd"}, nil)
	if err == nil {
		t.Fatal("audit failure did not block execution")
	}
	if _, err := f.db.Exec("DROP TRIGGER reject_execution_audit ON audit_logs; DROP FUNCTION reject_execution_audit()"); err != nil {
		t.Fatal(err)
	}
	var latestSequence struct {
		Result struct {
			Sequence uint64 `json:"sequence"`
		} `json:"result"`
	}
	status, err := call("get_execution_status", operation.ExecutionRequest{SessionID: result.Session.ID}, nil)
	expectedSequence := beforeAudit.Result.Sequence
	if err != nil || json.Unmarshal(status.Data, &latestSequence) != nil || latestSequence.Result.Sequence != expectedSequence {
		t.Fatalf("audit failure or stale request reached Agent: %s %v", status.Data, err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action=$1", "execution.policy.denied").Scan(&count); err != nil {
		t.Fatal(fmt.Errorf("denial audit missing: %w", err))
	}
	if count != len(dangerousTargets) {
		t.Fatal("dangerous-target denial audit count changed", count)
	}
}
