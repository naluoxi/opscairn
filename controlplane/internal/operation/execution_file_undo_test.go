package operation

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func TestFileUndoSourceRestoresWholeConfirmedTurnChain(t *testing.T) {
	f := newFileChangeFixture(t)
	first := fileChangeSnapshot("/etc/example.conf", "original A\n", "original-inode")
	middle := seedFileChange(t, f, 101, f.job.binding, first, "intermediate B\n", false)
	last := seedFileChange(t, f, 102, f.job.binding, middle, "final C\n", false)
	ctx := context.Background()
	sealed, restore, err := f.service.loadFileUndoSource(ctx, f.actor, 8, 102)
	if err != nil {
		t.Fatal(err)
	}
	if restore != first.Content || sealed.HostManagement == nil || sealed.HostManagement.File == nil || *sealed.HostManagement.File != last {
		t.Fatalf("undo must use the actual final C snapshot and restore A, not B: restore=%q sealed=%+v", restore, sealed)
	}
	if sealed.Binding.Resource != f.job.binding.Resource || sealed.Binding.AgentID != f.job.binding.AgentID {
		t.Fatal("undo source lost its original target")
	}
	if _, _, err := f.service.loadFileUndoSource(ctx, f.actor, 8, 101); err == nil {
		t.Fatal("an intermediate operation was accepted instead of the file list's final operation")
	}

	// A completed historical edit remains usable after its old login and
	// execution session expire; admission separately checks the current login.
	if _, err := f.db.Exec("UPDATE execution_operations SET session_hash='expired-original-login' WHERE id IN (101,102)"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE execution_sessions SET session_hash='expired-original-login',state='lost' WHERE id=21"); err != nil {
		t.Fatal(err)
	}
	sealed, restore, err = f.service.loadFileUndoSource(ctx, f.actor, 8, 102)
	if err != nil || restore != first.Content || sealed.HostManagement == nil || sealed.HostManagement.File == nil || *sealed.HostManagement.File != last {
		t.Fatalf("historical session/login expiry invalidated a confirmed source: restore=%q error=%v", restore, err)
	}
}

func TestFileUndoSourceRejectsEveryBrokenVersionLink(t *testing.T) {
	for _, changed := range []string{"content", "identity", "parent_identity", "mode", "uid", "gid", "size", "hash"} {
		t.Run(changed, func(t *testing.T) {
			f := newFileChangeFixture(t)
			first := fileChangeSnapshot("/etc/example.conf", "A\n", "original-inode")
			middle := seedFileChange(t, f, 101, f.job.binding, first, "B\n", false)
			switch changed {
			case "content":
				middle = fileChangeSnapshot(middle.Path, "external content\n", middle.Identity)
			case "identity":
				middle.Identity = "externally-replaced-inode"
			case "parent_identity":
				middle.ParentIdentity = "externally-replaced-parent"
			case "mode":
				middle.Mode = 0600
			case "uid":
				middle.UID++
			case "gid":
				middle.GID++
			case "size":
				middle.Size++
			case "hash":
				middle.Hash = "external-hash"
			}
			later := seedFileChange(t, f, 102, f.job.binding, middle, "C\n", false)
			seedFileChange(t, f, 103, f.job.binding, later, "D\n", false)
			if _, _, err := f.service.loadFileUndoSource(context.Background(), f.actor, 8, 103); err == nil {
				t.Fatalf("broken %s link allowed a partial or invented whole-turn undo", changed)
			}
		})
	}
}

func TestFileUndoSourceRejectsUnprovenAndNetZeroChanges(t *testing.T) {
	for _, invalid := range []string{"legacy", "legacy_chain", "missing_snapshot", "unknown_result", "wrong_result_id", "failed", "denied", "missing_finish", "running_turn", "net_zero"} {
		t.Run(invalid, func(t *testing.T) {
			f := newFileChangeFixture(t)
			first := fileChangeSnapshot("/etc/example.conf", "A\n", "original-inode")
			middle := seedFileChange(t, f, 101, f.job.binding, first, "B\n", invalid == "legacy" || invalid == "legacy_chain")
			source := idgen.ID(101)
			var statement string
			switch invalid {
			case "legacy_chain":
				seedFileChange(t, f, 102, f.job.binding, middle, "C\n", false)
				source = 102
			case "missing_snapshot":
				rewriteFileChangeResult(t, f, source, func(result map[string]any) { delete(result, "file_snapshot") })
			case "unknown_result":
				rewriteFileChangeResult(t, f, source, func(result map[string]any) { result["outcome_known"] = false })
			case "wrong_result_id":
				rewriteFileChangeResult(t, f, source, func(result map[string]any) { result["execution_id"] = "999" })
			case "failed":
				statement = "UPDATE execution_operations SET status='failed' WHERE id=101"
			case "denied":
				statement = "UPDATE execution_operations SET decision='denied' WHERE id=101"
			case "missing_finish":
				statement = "UPDATE execution_operations SET finished_at=NULL WHERE id=101"
			case "running_turn":
				if _, err := f.db.Exec("UPDATE ai_turns SET status='completed' WHERE id=11"); err != nil {
					t.Fatal(err)
				}
				statement = "UPDATE ai_turns SET status='running' WHERE id=13"
			case "net_zero":
				seedFileChange(t, f, 102, f.job.binding, middle, first.Content, false)
				source = 102
			}
			if statement != "" {
				if _, err := f.db.Exec(statement); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := f.service.loadFileUndoSource(context.Background(), f.actor, 8, source); err == nil {
				t.Fatalf("%s became an eligible undo source", invalid)
			}
		})
	}
}

func TestFileUndoSourceRejectsUnprovenChainHeadInsteadOfUndoingOnlyTail(t *testing.T) {
	for _, invalid := range []string{"missing_snapshot", "wrong_execution_id", "unknown_outcome", "changed_false"} {
		t.Run(invalid, func(t *testing.T) {
			f := newFileChangeFixture(t)
			first := fileChangeSnapshot("/etc/example.conf", "A\n", "original-inode")
			middle := seedFileChange(t, f, 101, f.job.binding, first, "B\n", false)
			seedFileChange(t, f, 102, f.job.binding, middle, "C\n", false)
			rewriteFileChangeResult(t, f, 101, func(result map[string]any) {
				switch invalid {
				case "missing_snapshot":
					delete(result, "file_snapshot")
				case "wrong_execution_id":
					result["execution_id"] = "999"
				case "unknown_outcome":
					result["outcome_known"] = false
				case "changed_false":
					result["changed"] = false
				}
			})
			if _, restore, err := f.service.loadFileUndoSource(context.Background(), f.actor, 8, 102); err == nil {
				t.Fatalf("unproven %s head was silently skipped; C must not be partially restored to %q", invalid, restore)
			}
		})
	}
}

func TestFileUndoSourceRequiresOwnedConversationAndCurrentResourceAccess(t *testing.T) {
	f := newFileChangeFixture(t)
	first := fileChangeSnapshot("/etc/example.conf", "A\n", "original-inode")
	seedFileChange(t, f, 101, f.job.binding, first, "B\n", false)
	ctx := context.Background()
	other := &auth.User{ID: f.actor.ID + 1, Username: "another-user"}
	for _, actor := range []*auth.User{nil, other} {
		if _, _, err := f.service.loadFileUndoSource(ctx, actor, 8, 101); err == nil {
			t.Fatal("another user obtained the original file undo source")
		}
	}
	if _, _, err := f.service.loadFileUndoSource(ctx, f.actor, 9, 101); err == nil {
		t.Fatal("undo source crossed conversation ownership")
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE host_id=7"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.service.loadFileUndoSource(ctx, f.actor, 8, 101); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("revoked host grant did not deny the source: %v", err)
	}
}

func TestV8FileToolsKeepV7ReadAndPartialEditContracts(t *testing.T) {
	f := newExecutionProgressFixture(t)
	snapshot := seedFileSnapshot(t, f, 43, true)
	ctx := context.Background()
	read := ExecutionRequest{Path: snapshot.Path}
	if plan, _, err := f.service.prepareHostManagement(ctx, f.actor, f.token, 8, f.job.item, "read_file", &read, 8, RequestApproval); err != nil || plan == nil {
		t.Fatalf("V8 lost dedicated Read support: plan=%+v error=%v", plan, err)
	}
	edit := ExecutionRequest{SnapshotID: 43, OldString: fileEditString("mysqld"), NewString: fileEditString("server")}
	plan, _, err := f.service.prepareHostManagement(ctx, f.actor, f.token, 8, f.job.item, "edit_file", &edit, 8, RequestApproval)
	if err != nil || plan == nil || plan.File == nil || *plan.File != snapshot || plan.After == nil || *plan.After != "[server]\n" || plan.Replacements != 1 {
		t.Fatalf("V8 lost the exact V7 partial Edit baseline/result: plan=%+v error=%v", plan, err)
	}
	for _, raw := range []string{
		`{"snapshot_id":"43","content":"uncontrolled complete replacement","old_string":"old","new_string":"new"}`,
		`{"snapshot_id":"43","old_string":"old","new_string":"\ud800"}`,
		`{"snapshot_id":"43","old_string":"old","new_string":"new","replace_all":null}`,
	} {
		if _, err := decodeHostManagementRequest([]byte(raw), 8, "edit_file"); ExecutionErrorCode(err) != "invalid_execution_arguments" {
			t.Fatalf("V8 weakened V7 parameter/Unicode validation: %q: %v", raw, err)
		}
	}
}

func TestFileUndoAdmissionIsManualIdempotentAndIndependentOfAIMode(t *testing.T) {
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFileChangeFixture(t)
			first := fileChangeSnapshot("/etc/example.conf", "A\n", "original-inode")
			seedFileChange(t, f, 101, f.job.binding, first, "B\n", false)
			if _, err := f.db.Exec("UPDATE execution_operations SET status='completed',finished_at=now() WHERE id=41"); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if err := f.service.SetMode(ctx, f.actor, f.token, 8, mode, true); err != nil {
				t.Fatal(err)
			}
			sealed, restore, err := f.service.loadFileUndoSource(ctx, f.actor, 8, 101)
			if err != nil {
				t.Fatal(err)
			}
			sealed.Binding.ID, sealed.Binding.State, sealed.Binding.Revision = 22, "opening", 1
			sealed.Binding.RemoteID = "fresh-undo-session"
			sealed.Request = ExecutionRequest{SessionID: 22, Path: first.Path}
			sealed.HostManagement.After = &restore
			sealed.FileUndo = &fileUndoIntent{SourceOperationID: 101, RequestID: uuid.NewString()}
			view, err := f.service.admitFileUndo(ctx, f.actor, f.token, 8, mode, sealed)
			if err != nil || view.Status != "prepared" || view.FileDiff == nil || view.FileDiff.Before != "B\n" || view.FileDiff.After != first.Content {
				t.Fatalf("manual admission lost exact inverse or prepared state: view=%+v error=%v", view, err)
			}
			f.service.mu.Lock()
			f.service.sessions[sealed.Binding.ID] = &managedExecution{
				owner: f.actor.ID, login: secrets.Hash(f.token), conversation: 8, binding: sealed.Binding,
				touched: time.Now(), fileUndoActive: true,
			}
			f.service.mu.Unlock()
			var tool idgen.ID
			var approval, mandatory bool
			var decision, reason string
			if err := f.db.QueryRow(`SELECT COALESCE(tool_id,0),requires_approval,mandatory,decision,reason
FROM execution_operations WHERE id=$1`, view.ID).Scan(&tool, &approval, &mandatory, &decision, &reason); err != nil {
				t.Fatal(err)
			}
			if tool != 0 || approval || mandatory || decision != "allowed" || reason != "manual_file_undo" {
				t.Fatalf("manual undo became an AI tool/approval: tool=%d approval=%v mandatory=%v decision=%s reason=%s", tool, approval, mandatory, decision, reason)
			}
			var reviews, audits int
			if err := f.db.QueryRow("SELECT count(*) FROM execution_reviews WHERE operation_id=$1", view.ID).Scan(&reviews); err != nil {
				t.Fatal(err)
			}
			if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='execution.file_undo.requested' AND target=$1", fmt.Sprint(view.ID)).Scan(&audits); err != nil {
				t.Fatal(err)
			}
			if reviews != 0 || audits != 1 {
				t.Fatalf("manual undo must record intent once without Reviewer: reviews=%d audits=%d", reviews, audits)
			}
			if err := f.service.SetMode(ctx, f.actor, f.token, 8, RequestApproval, false); err != nil {
				t.Fatal(err)
			}
			repeated, err := f.service.StartFileUndo(ctx, f.actor, f.token, 8, 101, sealed.FileUndo.RequestID)
			if err != nil || repeated.ID != view.ID || repeated.Status != "prepared" {
				t.Fatalf("mode change or duplicate click cancelled/replaced the manual operation: view=%+v error=%v", repeated, err)
			}
			if _, err := f.service.StartFileUndo(ctx, f.actor, f.token, 8, 102, sealed.FileUndo.RequestID); ExecutionErrorCode(err) != "file_undo_request_conflict" {
				t.Fatalf("same request UUID could target another source: %v", err)
			}
			other := sealed
			other.Binding.ID = 23
			other.FileUndo = &fileUndoIntent{SourceOperationID: 101, RequestID: uuid.NewString()}
			if _, err := f.service.admitFileUndo(ctx, f.actor, f.token, 8, mode, other); ExecutionErrorCode(err) != "file_undo_already_started" {
				t.Fatalf("same source admitted a second active undo: %v", err)
			}
			operations, err := f.service.Approvals(ctx, f.actor, f.token, 8)
			if err != nil {
				t.Fatal(err)
			}
			for _, operation := range operations {
				if operation.ID == view.ID {
					t.Fatal("manual undo appeared as a model operation or approval")
				}
			}

			// Retrieval is owned by the user and current authorization, not by
			// the login that happened to create this manual operation.
			_, token, err := f.audit.Authenticate(ctx, f.actor.Username, f.password)
			if err != nil {
				t.Fatal(err)
			}
			byID, err := f.service.FileUndo(ctx, f.actor, token, 8, view.ID)
			if err != nil || byID.ID != view.ID || byID.Status != "prepared" || byID.FileDiff == nil || byID.FileDiff.After != first.Content {
				t.Fatalf("new valid login could not read owned undo: view=%+v error=%v", byID, err)
			}
			byRequest, err := f.service.FileUndoRequest(ctx, f.actor, token, 8, sealed.FileUndo.RequestID)
			if err != nil || byRequest.ID != view.ID {
				t.Fatalf("new login could not recover the original request UUID: view=%+v error=%v", byRequest, err)
			}
			if _, err := f.db.Exec("UPDATE execution_operations SET status='unknown',finished_at=now() WHERE id=$1", view.ID); err != nil {
				t.Fatal(err)
			}
			repeated, err = f.service.StartFileUndo(ctx, f.actor, token, 8, 101, sealed.FileUndo.RequestID)
			if err != nil || repeated.ID != view.ID || repeated.Status != "unknown" {
				t.Fatalf("unknown request was retried or replaced: view=%+v error=%v", repeated, err)
			}
			if _, err := f.db.Exec("DELETE FROM host_grants WHERE host_id=7"); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.FileUndo(ctx, f.actor, token, 8, view.ID); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("revoked resource grant exposed the undo result: %v", err)
			}
		})
	}
}

func TestFileUndoPreparedRecoveryKeepsLiveWorkerAndFailsOnlyOrphan(t *testing.T) {
	f := newFileChangeFixture(t)
	first := fileChangeSnapshot("/etc/example.conf", "A\n", "original-inode")
	seedFileChange(t, f, 101, f.job.binding, first, "B\n", false)
	if _, err := f.db.Exec("UPDATE execution_operations SET status='completed',finished_at=now() WHERE id=41"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sealed, restore, err := f.service.loadFileUndoSource(ctx, f.actor, 8, 101)
	if err != nil {
		t.Fatal(err)
	}
	sealed.Binding.ID, sealed.Binding.State, sealed.Binding.Revision = 22, "opening", 1
	sealed.Request = ExecutionRequest{SessionID: 22, Path: first.Path}
	sealed.HostManagement.After = &restore
	sealed.FileUndo = &fileUndoIntent{SourceOperationID: 101, RequestID: uuid.NewString()}
	view, err := f.service.admitFileUndo(ctx, f.actor, f.token, 8, RequestApproval, sealed)
	if err != nil {
		t.Fatal(err)
	}
	item := &managedExecution{owner: f.actor.ID, login: secrets.Hash(f.token), conversation: 8, binding: sealed.Binding, touched: time.Now(), fileUndoActive: true}
	f.service.mu.Lock()
	f.service.sessions[item.binding.ID] = item
	f.service.mu.Unlock()
	if _, err := f.db.Exec("UPDATE ai_conversations SET archived=true WHERE id=8"); err != nil {
		t.Fatal(err)
	}
	status, err := f.service.FileUndo(ctx, f.actor, f.token, 8, view.ID)
	if err != nil || status.Status != "prepared" {
		t.Fatalf("archiving or a live worker's preflight cancelled the manual undo: view=%+v error=%v", status, err)
	}
	repeated, err := f.service.StartFileUndo(ctx, f.actor, f.token, 8, 101, sealed.FileUndo.RequestID)
	if err != nil || repeated.ID != view.ID || repeated.Status != "prepared" {
		t.Fatalf("an archived conversation lost its owned manual request: view=%+v error=%v", repeated, err)
	}
	f.service.mu.Lock()
	item.fileUndoActive = false
	f.service.mu.Unlock()
	status, err = f.service.FileUndoRequest(ctx, f.actor, f.token, 8, sealed.FileUndo.RequestID)
	if err != nil || status.ID != view.ID || status.Status != "failed" || status.Code != "file_undo_interrupted" {
		t.Fatalf("orphaned prepared undo did not resolve without dispatch: view=%+v error=%v", status, err)
	}
	repeated, err = f.service.StartFileUndo(ctx, f.actor, f.token, 8, 101, sealed.FileUndo.RequestID)
	if err != nil || repeated.ID != view.ID || repeated.Status != "failed" {
		t.Fatalf("recovery replaced or retried the interrupted request: view=%+v error=%v", repeated, err)
	}
	var operations int
	if err := f.db.QueryRow("SELECT count(*) FROM execution_operations WHERE undo_of_operation_id=101").Scan(&operations); err != nil {
		t.Fatal(err)
	}
	if operations != 1 {
		t.Fatalf("prepared recovery created another operation: %d", operations)
	}
}

func TestFileUndoAdmissionReservesConcurrentSourceAndRequestOnce(t *testing.T) {
	for _, reservation := range []string{"source", "request"} {
		t.Run(reservation, func(t *testing.T) {
			f := newFileChangeFixture(t)
			first := fileChangeSnapshot("/etc/first.conf", "A\n", "first-original")
			second := fileChangeSnapshot("/etc/second.conf", "other A\n", "second-original")
			seedFileChange(t, f, 101, f.job.binding, first, "B\n", false)
			seedFileChange(t, f, 102, f.job.binding, second, "other B\n", false)
			if _, err := f.db.Exec("UPDATE execution_operations SET status='completed',finished_at=now() WHERE id=41"); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			sharedRequest := uuid.NewString()
			seals := make([]sealedExecution, 2)
			for index := range seals {
				source := idgen.ID(101)
				request := uuid.NewString()
				if reservation == "request" {
					source += idgen.ID(index)
					request = sharedRequest
				}
				sealed, restore, err := f.service.loadFileUndoSource(ctx, f.actor, 8, source)
				if err != nil {
					t.Fatal(err)
				}
				sealed.Binding.ID, sealed.Binding.State, sealed.Binding.Revision = idgen.ID(22+index), "opening", 1
				sealed.Request = ExecutionRequest{SessionID: sealed.Binding.ID, Path: sealed.HostManagement.File.Path}
				sealed.HostManagement.After = &restore
				sealed.FileUndo = &fileUndoIntent{SourceOperationID: source, RequestID: request}
				seals[index] = sealed
			}
			start := make(chan struct{})
			results := make(chan error, len(seals))
			for _, sealed := range seals {
				go func() {
					<-start
					_, err := f.service.admitFileUndo(ctx, f.actor, f.token, 8, RequestApproval, sealed)
					results <- err
				}()
			}
			close(start)
			accepted := 0
			for range seals {
				if err := <-results; err == nil {
					accepted++
				}
			}
			var operations, sessions int
			if err := f.db.QueryRow("SELECT count(*) FROM execution_operations WHERE undo_of_operation_id IS NOT NULL").Scan(&operations); err != nil {
				t.Fatal(err)
			}
			if err := f.db.QueryRow("SELECT count(*) FROM execution_sessions WHERE id IN (22,23)").Scan(&sessions); err != nil {
				t.Fatal(err)
			}
			if accepted != 1 || operations != 1 || sessions != 1 {
				t.Fatalf("concurrent %s admitted duplicate undo or orphan session: accepted=%d operations=%d sessions=%d", reservation, accepted, operations, sessions)
			}
		})
	}
}
