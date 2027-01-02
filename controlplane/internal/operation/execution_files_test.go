package operation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

// These tests validate preparation against a real isolated PostgreSQL/Vault
// receipt. They do not dispatch an Agent request or edit a remote file.
func seedFileSnapshot(t *testing.T, f *executionProgressFixture, id idgen.ID, exists bool) execution.FileSnapshot {
	t.Helper()
	snapshot := execution.FileSnapshot{
		Path: "/etc/mysql/mariadb.conf.d/50-server.cnf", ParentPath: "/etc/mysql/mariadb.conf.d",
		ParentIdentity: "directory-baseline", Hash: strings.Repeat("a", 64), Exists: exists,
	}
	if exists {
		snapshot.Identity, snapshot.Content, snapshot.Mode = "file-baseline", "[mysqld]\n", 0644
	}
	sealed := sealedExecution{Action: "read_file", Binding: f.job.item.binding,
		Request: ExecutionRequest{SessionID: f.job.item.binding.ID, Path: snapshot.Path}}
	request, err := json.Marshal(sealed)
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(map[string]any{"file_snapshot": snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO execution_operations
(id,user_id,session_hash,conversation_id,execution_session_id,action,encrypted_request,request_sha256,mode,
policy_version,session_revision,requires_approval,mandatory,reason,decision,status,encrypted_result,expires_at)
VALUES($1,$2,$3,8,21,'read_file',$4,'file-snapshot-fixture','request',1,3,false,false,'','allowed','completed',$5,now()+interval '1 hour')`,
		id, f.actor.ID, secrets.Hash(f.token), f.vault.Seal(operationAAD(id), request),
		f.vault.Seal("execution-result:"+fmt.Sprint(id), result)); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestFileEditOptionalPathUsesBoundSnapshot(t *testing.T) {
	f := newExecutionProgressFixture(t)
	for index, exists := range []bool{false, true} {
		id := idgen.ID(43 + index)
		snapshot := seedFileSnapshot(t, f, id, exists)
		for _, filename := range []string{"", snapshot.Path, "/etc/mysql//mariadb.conf.d/./50-server.cnf"} {
			request := ExecutionRequest{SnapshotID: id, Path: filename, Content: "[mysqld]\nbind-address=127.0.0.1\n"}
			plan, _, err := f.service.prepareHostManagement(context.Background(), f.actor, f.token, 8, f.job.item, "edit_file", &request, 6, RequestApproval)
			if err != nil || plan == nil || plan.File == nil || *plan.File != snapshot || request.Path != snapshot.Path {
				t.Fatalf("optional path failed for exists=%v path=%q: request=%+v plan=%+v error=%v", exists, filename, request, plan, err)
			}
		}
	}
}

func TestFileEditOptionalPathCannotReplaceSnapshotTarget(t *testing.T) {
	f := newExecutionProgressFixture(t)
	snapshot := seedFileSnapshot(t, f, 43, true)
	for _, filename := range []string{
		"/etc/mysql/another.cnf", "etc/mysql/mariadb.conf.d/50-server.cnf", "/", snapshot.Path + "\x00",
		"/" + strings.Repeat("a", execution.MaxFilePathBytes),
	} {
		request := ExecutionRequest{SnapshotID: 43, Path: filename, Content: "[mysqld]\n"}
		plan, _, err := f.service.prepareHostManagement(context.Background(), f.actor, f.token, 8, f.job.item, "edit_file", &request, 6, RequestApproval)
		if ExecutionErrorCode(err) != "file_snapshot_target_mismatch" || plan != nil || request.Path != filename {
			t.Fatalf("mismatched target was accepted or misreported: path=%q plan=%+v error=%v", filename, plan, err)
		}
		if !strings.Contains(ExecutionErrorMessage(err), "path") || !strings.Contains(ExecutionErrorMessage(err), "snapshot_id") {
			t.Fatal("target mismatch feedback does not identify the inconsistent arguments")
		}
	}
	for _, filename := range []string{"", snapshot.Path} {
		request := ExecutionRequest{Path: filename, Content: "[mysqld]\n"}
		plan, _, err := f.service.prepareHostManagement(context.Background(), f.actor, f.token, 8, f.job.item, "edit_file", &request, 6, RequestApproval)
		if ExecutionErrorCode(err) != "file_snapshot_required" || plan != nil {
			t.Fatalf("missing snapshot was accepted or reported as a path failure: %v", err)
		}
	}
}

func TestFileEditOptionalPathRetainsOriginalSessionScope(t *testing.T) {
	f := newExecutionProgressFixture(t)
	snapshot := seedFileSnapshot(t, f, 43, true)
	ctx := context.Background()
	_, peer, err := f.audit.Authenticate(ctx, f.actor.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"peer-login", "same-session-after-command", "session", "agent", "instance", "remote-session", "resource", "conversation", "login", "owner"} {
		t.Run(change, func(t *testing.T) {
			item := &managedExecution{binding: f.job.item.binding}
			actor, token, conversation := f.actor, f.token, idgen.ID(8)
			switch change {
			case "peer-login":
				token = peer
			case "same-session-after-command":
				item.binding.Revision++
				item.binding.CWD = "/tmp/another-directory"
			case "session":
				item.binding.ID++
			case "agent":
				item.binding.AgentID += "-another"
			case "instance":
				item.binding.Instance += "-another"
			case "remote-session":
				item.binding.RemoteID += "-another"
			case "resource":
				item.binding.Resource.ID++
			case "conversation":
				conversation++
			case "login":
				token += "-another"
			case "owner":
				actor = &auth.User{ID: f.actor.ID + 1, Username: "another-owner"}
			}
			request := ExecutionRequest{SnapshotID: 43, Path: snapshot.Path, Content: "[mysqld]\n"}
			plan, _, err := f.service.prepareHostManagement(ctx, actor, token, conversation, item, "edit_file", &request, 6, RequestApproval)
			if change == "same-session-after-command" || change == "peer-login" {
				if err != nil || plan == nil || plan.File == nil || plan.File.Path != snapshot.Path {
					t.Fatalf("intervening command on the same original session invalidated the absolute snapshot: %v", err)
				}
			} else if ExecutionErrorCode(err) != "file_snapshot_invalid" || plan != nil {
				t.Fatalf("optional path bypassed %s binding: %+v %v", change, plan, err)
			}
		})
	}
}
