package operation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

func fileChangeSnapshot(filename, text, identity string) execution.FileSnapshot {
	return execution.FileSnapshot{
		Path: filename, ParentPath: path.Dir(filename), ParentIdentity: "parent-version", Identity: identity,
		Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(text))), Exists: true, Mode: 0644, Size: int64(len(text)), Content: text,
	}
}

func newFileChangeFixture(t *testing.T) *executionProgressFixture {
	t.Helper()
	f := newExecutionProgressFixture(t)
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status,finished_at)
VALUES(13,8,$1,'file edit turn','completed',now())`, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

// Seed encrypted controller receipts rather than model-visible tool results.
// This fixture exercises real PostgreSQL/Vault/ACL projection, not remote edits.
func seedFileChange(t *testing.T, f *executionProgressFixture, id idgen.ID, binding executionBinding, before execution.FileSnapshot, after string, legacy bool) execution.FileSnapshot {
	t.Helper()
	binding.Name = fmt.Sprintf("sealed asset %d", binding.Resource.ID)
	bound, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO execution_sessions(id,user_id,session_hash,conversation_id,transport,resource_kind,resource_id,encrypted_binding,state,revision)
VALUES($1,$2,$3,8,'agent','host',$4,$5,'closed',1) ON CONFLICT(id) DO NOTHING`, binding.ID, f.actor.ID, secrets.Hash(f.token), binding.Resource.ID, f.vault.Seal("execution-session:"+fmt.Sprint(binding.ID), bound)); err != nil {
		t.Fatal(err)
	}
	plan := &hostManagementPlan{File: &before}
	if !legacy {
		plan.After = &after
	}
	sealed := sealedExecution{Action: "edit_file", Binding: binding,
		Request: ExecutionRequest{SessionID: binding.ID, Content: after, Path: before.Path}, HostManagement: plan}
	request, err := json.Marshal(sealed)
	if err != nil {
		t.Fatal(err)
	}
	actual := before
	actual.Identity = fmt.Sprintf("published-%d", id)
	actual.Content, actual.Size, actual.Hash = after, int64(len(after)), fmt.Sprintf("%x", sha256.Sum256([]byte(after)))
	result := map[string]any{"execution_id": id, "status": "completed", "outcome_known": true, "changed": before.Content != after}
	if !legacy {
		result["file_snapshot"] = actual
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments)
VALUES($1,13,$2,'asset_edit_file','completed','')`, id, fmt.Sprint(id)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO execution_operations(id,user_id,session_hash,conversation_id,tool_id,execution_session_id,action,encrypted_request,request_sha256,mode,policy_version,requires_approval,mandatory,reason,decision,status,encrypted_result,expires_at,started_at,finished_at)
VALUES($1,$2,$3,8,$1,$4,'edit_file',$5,'file-change-fixture','full',1,false,false,'','allowed','completed',$6,now()+interval '1 hour',now(),now())`,
		id, f.actor.ID, secrets.Hash(f.token), binding.ID, f.vault.Seal(operationAAD(id), request), f.vault.Seal("execution-result:"+fmt.Sprint(id), encoded)); err != nil {
		t.Fatal(err)
	}
	return actual
}

func rewriteFileChangeResult(t *testing.T, f *executionProgressFixture, id idgen.ID, change func(map[string]any)) {
	t.Helper()
	var encrypted []byte
	if err := f.db.QueryRow("SELECT encrypted_result FROM execution_operations WHERE id=$1", id).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	plain, err := f.vault.Open("execution-result:"+fmt.Sprint(id), encrypted)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(plain, &result); err != nil {
		t.Fatal(err)
	}
	clear(plain)
	change(result)
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE execution_operations SET encrypted_result=$2 WHERE id=$1", id, f.vault.Seal("execution-result:"+fmt.Sprint(id), encoded)); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionFileChangesMergeConfirmedVersionsAndHideNetZero(t *testing.T) {
	f := newFileChangeFixture(t)
	first := fileChangeSnapshot("/etc/example.conf", "one\n", "original-inode")
	second := seedFileChange(t, f, 101, f.job.binding, first, "one\ntwo\n", false)
	seedFileChange(t, f, 102, f.job.binding, second, "one\nthree\nfour\n", false)
	zero := fileChangeSnapshot("/etc/reverted.conf", "original\n", "reverted-original")
	modified := seedFileChange(t, f, 103, f.job.binding, zero, "temporary\n", false)
	seedFileChange(t, f, 104, f.job.binding, modified, zero.Content, false)
	changes, err := f.service.FileChanges(context.Background(), f.actor, 8, 13)
	if err != nil || len(changes) != 1 {
		t.Fatalf("expected one net change: %+v %v", changes, err)
	}
	change := changes[0]
	if change.OperationID != 102 || change.AssetID != 7 || change.AssetName != "sealed asset 7" || change.Path != first.Path ||
		change.Before != first.Content || change.After != "one\nthree\nfour\n" || !change.NetKnown ||
		change.Added == nil || *change.Added != 2 || change.Removed == nil || *change.Removed != 0 {
		t.Fatalf("did not compute the first-to-last net diff: %+v", change)
	}
	if _, err := f.db.Exec("UPDATE ai_conversations SET archived=true WHERE id=8"); err != nil {
		t.Fatal(err)
	}
	if changes, err := f.service.FileChanges(context.Background(), f.actor, 8, 13); err != nil || len(changes) != 1 {
		t.Fatal("archiving hid authorized historical file effects", changes, err)
	}
}

func TestExecutionFileChangesKeepAssetAgentAndInstanceDistinct(t *testing.T) {
	f := newFileChangeFixture(t)
	if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES(17,'another asset')"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES(17,$1,true)", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	first := fileChangeSnapshot("/etc/same.conf", "before\n", "original")
	bindings := []executionBinding{f.job.binding, f.job.binding, f.job.binding, f.job.binding}
	bindings[1].ID, bindings[1].Resource.ID = 22, 17
	bindings[2].ID, bindings[2].AgentID = 23, "another-agent"
	bindings[3].ID, bindings[3].Instance = 24, strings.Repeat("c", 48)
	for index, binding := range bindings {
		seedFileChange(t, f, idgen.ID(101+index), binding, first, "after\n", false)
	}
	changes, err := f.service.FileChanges(context.Background(), f.actor, 8, 13)
	if err != nil || len(changes) != len(bindings) {
		t.Fatal("same-named files from different assets or Agent processes merged", changes, err)
	}
	for _, change := range changes {
		if !change.NetKnown || change.Added == nil || *change.Added != 1 || change.Removed == nil || *change.Removed != 1 {
			t.Fatalf("independent file effect lost its confirmed counts: %+v", change)
		}
	}
}

func TestExecutionFileChangesStopNetMergeAtExternalVersionChanges(t *testing.T) {
	for _, external := range []string{"content", "inode", "parent", "mode", "owner"} {
		t.Run(external, func(t *testing.T) {
			f := newFileChangeFixture(t)
			first := fileChangeSnapshot("/etc/example.conf", "original\n", "original")
			before := seedFileChange(t, f, 101, f.job.binding, first, "first edit\n", false)
			switch external {
			case "content":
				before = fileChangeSnapshot(before.Path, "external edit\n", before.Identity)
			case "inode":
				before.Identity = "external-inode"
			case "parent":
				before.ParentIdentity = "external-parent"
			case "mode":
				before.Mode = 0600
			case "owner":
				before.UID = 123
			}
			middle := seedFileChange(t, f, 102, f.job.binding, before, "second edit\n", false)
			seedFileChange(t, f, 103, f.job.binding, middle, "last edit\n", false)
			changes, err := f.service.FileChanges(context.Background(), f.actor, 8, 13)
			if err != nil || len(changes) != 1 {
				t.Fatal(changes, err)
			}
			change := changes[0]
			if change.NetKnown || change.Added != nil || change.Removed != nil || change.Before != before.Content || change.After != "last edit\n" || change.OperationID != 103 {
				t.Fatalf("external %s was attributed to the tool chain: %+v", external, change)
			}
		})
	}
}

func TestExecutionFileChangesExcludeUnconfirmedAndNonFileEffects(t *testing.T) {
	f := newFileChangeFixture(t)
	before := fileChangeSnapshot("/etc/example.conf", "before\n", "original")
	for index, excluded := range []string{"failed", "unknown", "cancelled", "denied", "read", "shell", "nochange", "outcome_unknown", "result_failed", "wrong_id", "invalid_snapshot", "missing_snapshot", "missing_finish", "no_tool"} {
		id := idgen.ID(101 + index)
		seedFileChange(t, f, id, f.job.binding, before, "after\n", false)
		switch excluded {
		case "failed", "unknown", "cancelled":
			if _, err := f.db.Exec("UPDATE execution_operations SET status=$2 WHERE id=$1", id, excluded); err != nil {
				t.Fatal(err)
			}
		case "denied":
			if _, err := f.db.Exec("UPDATE execution_operations SET decision='denied' WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
		case "read", "shell":
			action := "read_file"
			if excluded == "shell" {
				action = "execute_shell"
			}
			if _, err := f.db.Exec("UPDATE execution_operations SET action=$2 WHERE id=$1", id, action); err != nil {
				t.Fatal(err)
			}
		case "missing_finish":
			if _, err := f.db.Exec("UPDATE execution_operations SET finished_at=NULL WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
		case "no_tool":
			if _, err := f.db.Exec("UPDATE execution_operations SET tool_id=NULL WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
		default:
			rewriteFileChangeResult(t, f, id, func(result map[string]any) {
				switch excluded {
				case "nochange":
					result["changed"] = false
				case "outcome_unknown":
					result["outcome_known"] = false
				case "result_failed":
					result["status"] = "failed"
				case "wrong_id":
					result["execution_id"] = "1"
				case "invalid_snapshot":
					result["file_snapshot"].(map[string]any)["content"] = "unconfirmed text"
				case "missing_snapshot":
					delete(result, "file_snapshot")
				}
			})
		}
	}
	if changes, err := f.service.FileChanges(context.Background(), f.actor, 8, 13); err != nil || len(changes) != 0 {
		t.Fatal("unconfirmed, rejected or non-file operations counted as file effects", changes, err)
	}
}

func TestExecutionFileChangesLegacyReceiptsDoNotInventVersionChains(t *testing.T) {
	f := newFileChangeFixture(t)
	before := fileChangeSnapshot("/etc/example.conf", "before\n", "original")
	legacyAfter := seedFileChange(t, f, 101, f.job.binding, before, "legacy edit\n", true)
	changes, err := f.service.FileChanges(context.Background(), f.actor, 8, 13)
	if err != nil || len(changes) != 1 || changes[0].NetKnown || changes[0].Added != nil || changes[0].Removed != nil {
		t.Fatal("legacy receipt invented a post-publish snapshot", changes, err)
	}
	seedFileChange(t, f, 102, f.job.binding, legacyAfter, "new edit\n", false)
	changes, err = f.service.FileChanges(context.Background(), f.actor, 8, 13)
	if err != nil || len(changes) != 1 || changes[0].NetKnown || changes[0].Before != legacyAfter.Content || changes[0].After != "new edit\n" {
		t.Fatal("a later V7 receipt retroactively proved an older V6 version chain", changes, err)
	}
}

func TestExecutionFileChangesRequireEndedOwnedTurnAndCurrentAssetGrant(t *testing.T) {
	f := newFileChangeFixture(t)
	before := fileChangeSnapshot("/etc/example.conf", "before\n", "original")
	seedFileChange(t, f, 101, f.job.binding, before, "after\n", false)
	ctx := context.Background()
	admin, _, err := f.audit.CreateUserWithRole(ctx, "file-changes-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := f.audit.CreateUser(ctx, "file-changes-other")
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []*auth.User{nil, other, admin} {
		if changes, err := f.service.FileChanges(ctx, actor, 8, 13); err == nil || len(changes) != 0 {
			t.Fatal("another user read the owner's file effects", changes, err)
		}
	}
	if changes, err := f.service.FileChanges(ctx, f.actor, 9, 13); err == nil || len(changes) != 0 {
		t.Fatal("a turn was accepted under another conversation", changes, err)
	}
	if _, err := f.db.Exec("UPDATE ai_turns SET status='completed' WHERE id=11; UPDATE ai_turns SET status='running' WHERE id=13"); err != nil {
		t.Fatal(err)
	}
	if changes, err := f.service.FileChanges(ctx, f.actor, 8, 13); err != nil || len(changes) != 0 {
		t.Fatal("a running turn exposed its end-of-turn file summary", changes, err)
	}
	if _, err := f.db.Exec("UPDATE ai_turns SET status='completed' WHERE id=13; DELETE FROM host_grants WHERE host_id=7"); err != nil {
		t.Fatal(err)
	}
	if changes, err := f.service.FileChanges(ctx, f.actor, 8, 13); err != nil || len(changes) != 0 {
		t.Fatal("revoked asset grant exposed historical file content", changes, err)
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if changes, err := f.service.FileChanges(ctx, f.actor, 8, 13); !errors.Is(err, authz.ErrDenied) || len(changes) != 0 {
		t.Fatal("disabled owner read file effects", changes, err)
	}
}

func TestExecutionFileChangeLineCounts(t *testing.T) {
	for _, test := range []struct {
		before, after  string
		added, removed int
	}{
		{"", "", 0, 0},
		{"", "new\n", 1, 0},
		{"old\n", "", 0, 1},
		{"same\nold\nend\n", "same\nnew\nend\n", 1, 1},
		{"one\ntwo\n", "two\none\n", 1, 1},
		{"line\n", "line", 1, 1},
		{"原文\r\n", "新文\r\n", 1, 1},
	} {
		added, removed := fileChangeLineCounts(test.before, test.after)
		if added != test.added || removed != test.removed {
			t.Fatalf("line counts %q -> %q: got +%d/-%d want +%d/-%d", test.before, test.after, added, removed, test.added, test.removed)
		}
	}
}
