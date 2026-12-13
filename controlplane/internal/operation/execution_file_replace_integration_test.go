package operation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

func seedPartialFileReceipt(t *testing.T, f *executionProgressFixture, id idgen.ID, sealed sealedExecution, result any, status string) {
	t.Helper()
	request, err := json.Marshal(sealed)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO execution_operations
(id,user_id,session_hash,conversation_id,execution_session_id,action,encrypted_request,request_sha256,mode,
policy_version,session_revision,requires_approval,mandatory,reason,decision,status,encrypted_result,expires_at)
VALUES($1,$2,$3,8,21,$4,$5,'partial-file-fixture','request',1,3,false,false,'','allowed',$6,$7,now()+interval '1 hour')`,
		id, f.actor.ID, secrets.Hash(f.token), sealed.Action, f.vault.Seal(operationAAD(id), request), status,
		f.vault.Seal("execution-result:"+fmt.Sprint(id), data)); err != nil {
		t.Fatal(err)
	}
}

func TestApplicationFileApprovalModes(t *testing.T) {
	f := newExecutionProgressFixture(t)
	snapshot := seedFileSnapshot(t, f, 43, true)
	snapshot.Path = snapshot.ParentPath + "/.env.example"
	const prefix = "\ufeffrequire_password=false\r\nDB_PASSWORD=${DB_PASSWORD}\r\npassword: null\r\nTOKEN=fixture\r\n"
	snapshot.Content = prefix + "PORT=8080\r\n"
	snapshot.Size = int64(len(snapshot.Content))
	snapshot.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(snapshot.Content)))
	seedPartialFileReceipt(t, f, 44, sealedExecution{Action: "read_file", Binding: f.job.item.binding}, map[string]any{"file_snapshot": snapshot}, "completed")
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		read := ExecutionRequest{Path: snapshot.Path}
		_, risk, err := f.service.prepareHostManagement(t.Context(), f.actor, f.token, 8, f.job.item, "read_file", &read, InlineSessionToolVersion, mode)
		if err != nil || risk != (Risk{}) {
			t.Fatalf("%s read required approval: %+v %v", mode, risk, err)
		}
		edit := ExecutionRequest{SnapshotID: 44, OldString: fileEditString("PORT=8080"), NewString: fileEditString("PORT=8081")}
		plan, risk, err := f.service.prepareHostManagement(t.Context(), f.actor, f.token, 8, f.job.item, "edit_file", &edit, InlineSessionToolVersion, mode)
		if err != nil || risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
			t.Fatalf("%s edit routing: %+v %v", mode, risk, err)
		}
		if plan.After == nil || *plan.After != prefix+"PORT=8081\r\n" || plan.File.Content != snapshot.Content || plan.Replacements != 1 {
			t.Fatal("edit changed unrelated content or its baseline")
		}
	}
}

func TestPartialFileEditPreparationKeepsVersionContracts(t *testing.T) {
	f := newExecutionProgressFixture(t)
	snapshot := seedFileSnapshot(t, f, 43, true)
	seedFileSnapshot(t, f, 44, false)
	repeated := snapshot
	repeated.Content = "old old\r\n"
	repeated.Size, repeated.Hash = int64(len(repeated.Content)), fmt.Sprintf("%x", sha256.Sum256([]byte(repeated.Content)))
	seedPartialFileReceipt(t, f, 45, sealedExecution{Action: "read_file", Binding: f.job.item.binding}, map[string]any{"file_snapshot": repeated}, "completed")
	ctx := context.Background()
	for _, test := range []struct {
		name    string
		version int
		request ExecutionRequest
		code    string
	}{
		{name: "v7", version: 7, request: ExecutionRequest{SnapshotID: 43, OldString: fileEditString("mysqld"), NewString: fileEditString("server")}},
		{name: "v8", version: 8, request: ExecutionRequest{SnapshotID: 43, OldString: fileEditString("mysqld"), NewString: fileEditString("server")}},
		{name: "v9", version: 9, request: ExecutionRequest{SnapshotID: 43, OldString: fileEditString("mysqld"), NewString: fileEditString("server")}},
		{name: "v10-unsupported", version: 10, request: ExecutionRequest{Path: "/tmp/probe"}, code: "invalid_execution_arguments"},
		{name: "v5-unsupported", version: 5, request: ExecutionRequest{Path: "/tmp/probe"}, code: "invalid_execution_arguments"},
		{name: "v7-delete", version: 7, request: ExecutionRequest{SnapshotID: 43, OldString: fileEditString("mysqld"), NewString: fileEditString("")}},
		{name: "v6-full-content", version: 6, request: ExecutionRequest{SnapshotID: 43, Content: "new complete content\n"}},
		{name: "v6-create", version: 6, request: ExecutionRequest{SnapshotID: 44, Content: "new complete content\n"}},
		{name: "v6-empty-content", version: 6, request: ExecutionRequest{SnapshotID: 43}},
		{name: "v7-missing-file", version: 7, request: ExecutionRequest{SnapshotID: 44, OldString: fileEditString("old"), NewString: fileEditString("new")}, code: "file_not_found"},
		{name: "v7-requires-read", version: 7, request: ExecutionRequest{OldString: fileEditString("old"), NewString: fileEditString("new")}, code: "file_snapshot_required"},
		{name: "v7-forbids-content", version: 7, request: ExecutionRequest{SnapshotID: 43, Content: "whole file", OldString: fileEditString("old"), NewString: fileEditString("new")}, code: "invalid_execution_arguments"},
		{name: "v7-requires-old", version: 7, request: ExecutionRequest{SnapshotID: 43, NewString: fileEditString("")}, code: "invalid_execution_arguments"},
		{name: "v7-requires-new", version: 7, request: ExecutionRequest{SnapshotID: 43, OldString: fileEditString("old")}, code: "invalid_execution_arguments"},
		{name: "v6-forbids-partial", version: 6, request: ExecutionRequest{SnapshotID: 43, OldString: fileEditString("old"), NewString: fileEditString("new")}, code: "invalid_execution_arguments"},
		{name: "v6-forbids-replace-all", version: 6, request: ExecutionRequest{SnapshotID: 43, Content: "whole file", ReplaceAll: fileEditBool(false)}, code: "invalid_execution_arguments"},
		{name: "v7-no-match", version: 7, request: ExecutionRequest{SnapshotID: 43, OldString: fileEditString("missing"), NewString: fileEditString("new")}, code: "file_match_not_found"},
		{name: "v7-multiple-match", version: 7, request: ExecutionRequest{SnapshotID: 45, OldString: fileEditString("old"), NewString: fileEditString("new")}, code: "file_match_ambiguous"},
		{name: "v7-target-mismatch", version: 7, request: ExecutionRequest{SnapshotID: 43, Path: "/etc/another.conf", OldString: fileEditString("mysqld"), NewString: fileEditString("server")}, code: "file_snapshot_target_mismatch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := test.request
			plan, _, err := f.service.prepareHostManagement(ctx, f.actor, f.token, 8, f.job.item, "edit_file", &request, test.version, RequestApproval)
			if test.code != "" {
				if ExecutionErrorCode(err) != test.code || plan != nil {
					t.Fatalf("invalid request obtained a plan or lost its cause: plan=%+v error=%v", plan, err)
				}
				return
			}
			if err != nil || plan == nil || plan.File == nil || request.Path != snapshot.Path {
				t.Fatalf("valid version-specific request failed: %+v %v", plan, err)
			}
			if test.version == 6 {
				if plan.After != nil || plan.Replacements != 0 || request.Content != test.request.Content {
					t.Fatal("V6 full-content behavior was changed")
				}
			} else if plan.After == nil || *plan.After != strings.ReplaceAll(snapshot.Content, *request.OldString, *request.NewString) || plan.Replacements != 1 || request.Content != "" || request.OldString != test.request.OldString || request.NewString != test.request.NewString {
				t.Fatalf("V7 did not seal the exact computed result and original inputs: plan=%+v request=%+v", plan, request)
			}
		})
	}
	for _, replacement := range []string{"new", ""} {
		request := ExecutionRequest{SnapshotID: 45, OldString: fileEditString("old"), NewString: fileEditString(replacement), ReplaceAll: fileEditBool(true)}
		plan, _, err := f.service.prepareHostManagement(ctx, f.actor, f.token, 8, f.job.item, "edit_file", &request, 7, RequestApproval)
		if err != nil || plan == nil || plan.After == nil || plan.Replacements != 2 || *plan.After != strings.ReplaceAll(repeated.Content, "old", replacement) {
			t.Fatalf("explicit replace_all lost count or exact empty replacement: %+v %v", plan, err)
		}
	}
	for _, version := range []int{6, 7, 8, 9} {
		request := ExecutionRequest{Path: "/tmp/missing-file"}
		plan, _, err := f.service.prepareHostManagement(ctx, f.actor, f.token, 8, f.job.item, "read_file", &request, version, RequestApproval)
		if err != nil || plan == nil {
			t.Fatalf("Read missing-file capability changed in V%d: %v", version, err)
		}
	}
}

func TestPartialFileEditSuccessfulBaselineCanContinueOnlyInOriginalScope(t *testing.T) {
	f := newExecutionProgressFixture(t)
	snapshot := seedFileSnapshot(t, f, 43, true)
	request := ExecutionRequest{SnapshotID: 43, OldString: fileEditString("mysqld"), NewString: fileEditString("server")}
	plan, _, err := f.service.prepareHostManagement(context.Background(), f.actor, f.token, 8, f.job.item, "edit_file", &request, 7, RequestApproval)
	if err != nil {
		t.Fatal(err)
	}
	sealed := sealedExecution{Action: "edit_file", Request: request, Binding: f.job.item.binding, HostManagement: plan}
	actual := snapshot
	actual.Content, actual.Identity = *plan.After, "new-actual-file-identity"
	actual.Size, actual.Hash = int64(len(actual.Content)), fmt.Sprintf("%x", sha256.Sum256([]byte(actual.Content)))
	data, err := f.service.managementResult(sealed, 44, &execution.ManagementResponse{ID: "44", Status: "completed", OutcomeKnown: true, File: &actual}, nil)
	if err != nil {
		t.Fatal(err)
	}
	seedPartialFileReceipt(t, f, 44, sealed, data, "completed")
	for _, change := range []string{"same-session", "owner", "login", "conversation", "session", "agent", "instance", "remote", "resource", "legacy-version"} {
		t.Run(change, func(t *testing.T) {
			item := &managedExecution{binding: f.job.item.binding}
			actor, token, conversation, version := f.actor, f.token, idgen.ID(8), 7
			switch change {
			case "same-session":
				item.binding.Revision++
				item.binding.CWD = "/another"
			case "owner":
				actor = &auth.User{ID: f.actor.ID + 1, Username: "another"}
			case "login":
				token += "-another"
			case "conversation":
				conversation++
			case "session":
				item.binding.ID++
			case "agent":
				item.binding.AgentID += "-another"
			case "instance":
				item.binding.Instance += "-another"
			case "remote":
				item.binding.RemoteID += "-another"
			case "resource":
				item.binding.Resource.ID++
			case "legacy-version":
				version = 6
			}
			next := ExecutionRequest{SnapshotID: 44, OldString: fileEditString("server"), NewString: fileEditString("database")}
			if version == 6 {
				next = ExecutionRequest{SnapshotID: 44, Content: "complete content"}
			}
			plan, _, err := f.service.prepareHostManagement(context.Background(), actor, token, conversation, item, "edit_file", &next, version, RequestApproval)
			if change == "same-session" {
				if err != nil || plan.File == nil || *plan.File != actual || plan.After == nil || *plan.After != "[database]\n" {
					t.Fatalf("successful actual new baseline could not continue: plan=%+v error=%v", plan, err)
				}
			} else if ExecutionErrorCode(err) != "file_snapshot_invalid" || plan != nil {
				t.Fatalf("new baseline bypassed %s binding: %+v %v", change, plan, err)
			}
		})
	}
	for _, status := range []string{"failed", "unknown", "cancelled", "running"} {
		if _, err := f.db.Exec("UPDATE execution_operations SET status=$2 WHERE id=$1", 44, status); err != nil {
			t.Fatal(err)
		}
		next := ExecutionRequest{SnapshotID: 44, OldString: fileEditString("server"), NewString: fileEditString("database")}
		plan, _, err := f.service.prepareHostManagement(context.Background(), f.actor, f.token, 8, f.job.item, "edit_file", &next, 7, RequestApproval)
		if plan != nil || ExecutionErrorCode(err) != "file_snapshot_invalid" {
			t.Fatalf("%s receipt became a new file baseline: %+v %v", status, plan, err)
		}
	}
}

func TestPartialFileEditRejectsUnknownOrForgedBaselineSources(t *testing.T) {
	f := newExecutionProgressFixture(t)
	for index, change := range []string{"shell", "legacy-edit", "missing-actual-snapshot", "different-actual-content"} {
		sealed, actual := partialEditReceipt()
		sealed.Binding = f.job.item.binding
		data := map[string]any{"file_snapshot": actual}
		switch change {
		case "shell":
			sealed.Action = "execute_shell"
		case "legacy-edit":
			sealed.HostManagement.After = nil
		case "missing-actual-snapshot":
			delete(data, "file_snapshot")
		case "different-actual-content":
			actual.Content = "outside change"
			data["file_snapshot"] = actual
		}
		id := idgen.ID(43 + index)
		seedPartialFileReceipt(t, f, id, sealed, data, "completed")
		next := ExecutionRequest{SnapshotID: id, OldString: fileEditString("new"), NewString: fileEditString("next")}
		plan, _, err := f.service.prepareHostManagement(context.Background(), f.actor, f.token, 8, f.job.item, "edit_file", &next, 7, RequestApproval)
		if plan != nil || ExecutionErrorCode(err) != "file_snapshot_invalid" {
			t.Fatalf("%s became a usable file baseline: %+v %v", change, plan, err)
		}
	}
}

func TestPartialFileEditFieldsCannotCrossToolVersionsOrOtherActions(t *testing.T) {
	f := newExecutionProgressFixture(t)
	for _, test := range []struct {
		name, action, extra string
		version             int
	}{
		{"legacy-old-null", "edit_file", `,"old_string":null`, 6},
		{"legacy-new", "edit_file", `,"new_string":""`, 6},
		{"legacy-replace", "edit_file", `,"replace_all":false`, 6},
		{"v7-full-content", "edit_file", `,"content":""`, 7},
		{"v7-null-replace", "edit_file", `,"replace_all":null`, 7},
		{"v9-full-content", "edit_file", `,"content":""`, 9},
		{"v9-null-replace", "edit_file", `,"replace_all":null`, 9},
		{"v9-read-new-null", "read_file", `,"new_string":null`, 9},
		{"read-new-null", "read_file", `,"new_string":null`, 7},
		{"shell-old-null", "execute_shell", `,"old_string":null`, 7},
		{"SQL-new", "execute_sql", `,"new_string":""`, 7},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=$1 WHERE id=8", test.version); err != nil {
				t.Fatal(err)
			}
			raw := json.RawMessage(`{"session_id":"21","description":"Edit a setting","reason":"Apply the requested setting"` + test.extra + `}`)
			_, err := f.service.Execute(context.Background(), f.actor, f.token, 8, 0, test.action, raw, nil)
			if ExecutionErrorCode(err) != "invalid_execution_arguments" {
				t.Fatalf("wrong-version/cross-action field reached execution: %v", err)
			}
		})
	}
}

func TestV9FileToolsRequireCurrentAgentTerminalGrant(t *testing.T) {
	f := newExecutionProgressFixture(t)
	snapshot := seedFileSnapshot(t, f, 43, true)
	f.job.item.job = nil
	f.service.mu.Lock()
	f.service.sessions[f.job.binding.ID] = f.job.item
	f.service.mu.Unlock()
	if _, err := f.db.Exec(`UPDATE ai_conversations SET tool_version=9 WHERE id=8;
UPDATE host_grants SET agent_terminal=false WHERE host_id=7`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action  string
		request ExecutionRequest
	}{
		{"read_file", ExecutionRequest{Path: snapshot.Path}},
		{"edit_file", ExecutionRequest{SnapshotID: 43, OldString: fileEditString("mysqld"), NewString: fileEditString("server")}},
	} {
		tc.request.SessionID = f.job.binding.ID
		tc.request.Description, tc.request.Reason = "Access the test file", "Verify TOKEN=fixture after access revocation"
		raw, err := json.Marshal(tc.request)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.service.Execute(context.Background(), f.actor, f.token, 8, 0, tc.action, raw, nil)
		if !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("V9 %s after Agent terminal revocation returned %v, want permission denied", tc.action, err)
		}
	}
}

func TestPartialFileEditRetainedUnconfirmedSnapshotStaysUnknown(t *testing.T) {
	f := newExecutionProgressFixture(t)
	sealed, actual := partialEditReceipt()
	sealed.Binding = f.job.item.binding
	seedPartialFileReceipt(t, f, 43, sealed, managementPendingData(43, nil), "unknown")
	response := &execution.ManagementResponse{ID: "43", Status: "completed", OutcomeKnown: true, File: &actual}
	actual.Hash = strings.Repeat("0", 64)
	encoded, status, err := f.service.retainedManagementResult(f.actor, 43, sealed, response, nil)
	if err != nil || status != "unknown" || !strings.Contains(string(encoded), `"status":"unknown"`) || strings.Contains(string(encoded), `"snapshot_id"`) {
		t.Fatalf("unconfirmed actual snapshot became terminal or a baseline: status=%s result=%s error=%v", status, encoded, err)
	}
	clear(encoded)
	var storedStatus string
	if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=43").Scan(&storedStatus); err != nil || storedStatus != "unknown" {
		t.Fatalf("unconfirmed snapshot was persisted as %q: %v", storedStatus, err)
	}
	outcome, handled, err := f.service.hostManagementOutput(context.Background(), f.actor, f.token, 8, 43)
	if err != nil || !handled || !outcome.Stop || !outcome.Failed || !strings.Contains(string(outcome.Data), `"outcome_known":false`) {
		t.Fatalf("unavailable retained receipt allowed later execution: handled=%v outcome=%+v error=%v", handled, outcome, err)
	}
	request := ExecutionRequest{SnapshotID: 43, OldString: fileEditString("new"), NewString: fileEditString("next")}
	plan, _, err := f.service.prepareHostManagement(context.Background(), f.actor, f.token, 8, f.job.item, "edit_file", &request, 7, RequestApproval)
	if plan != nil || ExecutionErrorCode(err) != "file_snapshot_invalid" {
		t.Fatalf("unknown operation became an edit baseline: %+v %v", plan, err)
	}
	actual.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(actual.Content)))
	encoded, status, err = f.service.retainedManagementResult(f.actor, 43, sealed, response, nil)
	if err != nil || status != "completed" {
		t.Fatalf("original receipt could not reconcile after actual confirmation: %s %v", status, err)
	}
	clear(encoded)
	outcome, handled, err = f.service.hostManagementOutput(context.Background(), f.actor, f.token, 8, 43)
	if err != nil || !handled || outcome.Stop || outcome.Failed || !strings.Contains(string(outcome.Data), `"snapshot_id":"43"`) {
		t.Fatalf("confirmed retained receipt was not available without redispatch: handled=%v outcome=%+v error=%v", handled, outcome, err)
	}
}

func TestFileReceiptReplayUsesOriginalResultVersion(t *testing.T) {
	f := newExecutionProgressFixture(t)
	for i, version := range []resultVersion{0, currentResultVersion} {
		id := idgen.ID(43 + i)
		sealed := sealedExecution{Action: "read_file", Binding: f.job.item.binding, ResultVersion: version}
		seedPartialFileReceipt(t, f, id, sealed, map[string]any{
			"content": "TOKEN=fixture-page", "file_snapshot": map[string]string{"content": "internal-only"},
		}, "completed")
		out, handled, err := f.service.hostManagementOutput(t.Context(), f.actor, f.token, 8, id)
		if err != nil || !handled || out.Failed {
			t.Fatal("file output unavailable", err)
		}
		text := string(out.Data)
		if strings.Contains(text, "internal-only") || strings.Contains(text, "fixture-page") != (version == currentResultVersion) ||
			strings.Contains(text, "[REDACTED]") != (version == 0) {
			t.Fatalf("unexpected file projection for result version %d", version)
		}
	}
}
