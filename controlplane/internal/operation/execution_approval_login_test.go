package operation

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/proto/execution"
)

// This exercises the login binding with real PostgreSQL and authentication.
// The prepared ledger belongs to the fixture; no remote command is dispatched.
func TestExecutionApprovalSharedButDispatchBoundToOriginalRequest(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx := context.Background()
	_, otherToken, err := f.audit.Authenticate(ctx, f.actor.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	if otherToken == f.token {
		t.Fatal("a new login reused the original session")
	}
	if _, err := f.db.Exec(`UPDATE execution_operations
SET decision='pending',status='prepared',mode='request',requires_approval=true,
session_revision=3,started_at=NULL,finished_at=NULL
WHERE id=41`); err != nil {
		t.Fatal(err)
	}
	// Visibility no longer depends on a receipt having a terminal timestamp.
	if _, err := f.db.Exec("UPDATE execution_operations SET finished_at=NULL WHERE id=42"); err != nil {
		t.Fatal(err)
	}

	views, err := f.service.Approvals(ctx, f.actor, f.token, 8)
	if err != nil || len(views) != 2 || views[1].ID != 41 || views[1].Decision != "pending" {
		t.Fatal("original login lost its pending approval", views, err)
	}
	if views, err := f.service.Approvals(ctx, f.actor, otherToken, 8); err != nil || len(views) != 2 || views[1].Decision != "pending" {
		t.Fatal("second login missing pending approval", views, err)
	}
	for _, approve := range []bool{false, true} {
		if err := f.service.Decide(ctx, f.actor, otherToken, 8, 41, "wrong-digest", approve); err == nil {
			t.Fatal("wrong digest could decide the approval", approve)
		}
	}
	var decision, status string
	if err := f.db.QueryRow("SELECT decision,status FROM execution_operations WHERE id=41").Scan(&decision, &status); err != nil || decision != "pending" || status != "prepared" {
		t.Fatal("failed foreign decisions changed the original request", decision, status, err)
	}
	if err := f.service.Decide(ctx, f.actor, otherToken, 8, 41, "progress-fixture", true); err != nil {
		t.Fatal("second login could not approve", err)
	}
	if err := f.service.Decide(ctx, f.actor, f.token, 8, 41, "progress-fixture", false); err == nil {
		t.Fatal("duplicate decision accepted")
	}
	if err := f.service.consume(ctx, f.actor, otherToken, 8, 41, f.job.binding, 1, nil); err == nil {
		t.Fatal("another login consumed the original approval")
	}
	if err := f.db.QueryRow("SELECT decision,status FROM execution_operations WHERE id=41").Scan(&decision, &status); err != nil || decision != "allowed" || status != "prepared" {
		t.Fatal("foreign consumption changed the approved request", decision, status, err)
	}
	if err := f.service.consume(ctx, f.actor, f.token, 8, 41, f.job.binding, 1, nil); err != nil {
		t.Fatal("original login could not consume its approval", err)
	}
}

func TestApprovedAgentExecutionRequiresCurrentTerminalGrant(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec(`UPDATE execution_operations
SET decision='pending',status='prepared',mode='request',requires_approval=true,
session_revision=3,started_at=NULL WHERE id=41`); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Decide(ctx, f.actor, f.token, 8, 41, "progress-fixture", true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE host_grants SET agent_terminal=false WHERE user_id=$1 AND host_id=7", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.consume(ctx, f.actor, f.token, 8, 41, f.job.binding, 1, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("dispatch after revocation returned %v, want permission denied", err)
	}
	var unstarted bool
	if err := f.db.QueryRow("SELECT status='prepared' AND started_at IS NULL FROM execution_operations WHERE id=41").Scan(&unstarted); err != nil || !unstarted {
		t.Fatal("revoked operation was not left undispatched", err)
	}
}

func seedTerminalFileApproval(t *testing.T, f *executionProgressFixture) {
	t.Helper()
	sealed := sealedExecution{
		Action: "edit_file", Binding: f.job.binding, PolicyVersion: 1, ReviewPurpose: "advice",
		Request: ExecutionRequest{SessionID: 21, SnapshotID: 40, Path: "/etc/example.conf", Content: "new content\n",
			Description: "Update the requested configuration", Reason: "Apply the user's setting"},
		HostManagement: &hostManagementPlan{File: &execution.FileSnapshot{Path: "/etc/example.conf", Content: "old content\n", Exists: true}},
	}
	request, err := json.Marshal(sealed)
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(ReviewResult{Decision: "approve", Risk: "low", Explanation: "Retained review advice", Recommendation: "Preserve unrelated settings"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE execution_operations
SET action='edit_file',encrypted_request=$1,finished_at=now() WHERE id=42`, f.vault.Seal(operationAAD(42), request)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO execution_reviews
(operation_id,model_id,model_version,settings_version,status,risk,encrypted_result,finished_at)
VALUES(42,1,1,1,'approved','low',$1,now())`, f.vault.Seal("execution-review:42", result)); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionTerminalApprovalHistorySurvivesOwnerLogin(t *testing.T) {
	f := newExecutionProgressFixture(t)
	seedTerminalFileApproval(t, f)
	ctx := context.Background()
	_, currentToken, err := f.audit.Authenticate(ctx, f.actor.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.audit.RevokeSession(ctx, f.token); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"completed", "failed", "unknown", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			if _, err := f.db.Exec("UPDATE execution_operations SET status=$1,finished_at=now() WHERE id=42", status); err != nil {
				t.Fatal(err)
			}
			views, err := f.service.Approvals(ctx, f.actor, currentToken, 8)
			if err != nil || len(views) != 2 || views[0].ID != 42 || views[0].Status != status {
				t.Fatalf("current owner lost terminal history: %+v %v", views, err)
			}
			view := views[0]
			if view.FileDiff == nil || view.FileDiff.Path != "/etc/example.conf" || view.FileDiff.Before != "old content\n" || view.FileDiff.After != "new content\n" ||
				view.Review == nil || view.Review.Explanation != "Retained review advice" || view.Review.Recommendation != "Preserve unrelated settings" {
				t.Fatalf("terminal history dropped its original file diff or reviewer advice: %+v", view)
			}
			for _, approve := range []bool{false, true} {
				if err := f.service.Decide(ctx, f.actor, currentToken, 8, 42, view.Digest, approve); err == nil {
					t.Fatal("historical access allowed a decision from a new login")
				}
			}
			if err := f.service.consume(ctx, f.actor, currentToken, 8, 42, f.job.binding, 1, nil); err == nil {
				t.Fatal("historical access allowed consumption from a new login")
			}
			var retained string
			if err := f.db.QueryRow("SELECT status FROM execution_operations WHERE id=42").Scan(&retained); err != nil || retained != status {
				t.Fatal("history reads or rejected decisions changed the operation", retained, err)
			}
		})
	}
	for _, status := range []string{"prepared", "running", "unknown", "completed", "failed", "cancelled"} {
		if _, err := f.db.Exec("UPDATE execution_operations SET status=$1,finished_at=NULL WHERE id=42", status); err != nil {
			t.Fatal(err)
		}
		if views, err := f.service.Approvals(ctx, f.actor, currentToken, 8); err != nil || len(views) != 2 {
			t.Fatalf("second login missing %s receipt: %+v %v", status, views, err)
		}
	}
}

func TestExecutionTerminalApprovalHistoryRequiresCurrentOwnerAndResourceGrant(t *testing.T) {
	f := newExecutionProgressFixture(t)
	seedTerminalFileApproval(t, f)
	ctx := context.Background()
	_, currentToken, err := f.audit.Authenticate(ctx, f.actor.Username, f.password)
	if err != nil {
		t.Fatal(err)
	}
	other, password, err := f.audit.CreateUser(ctx, "approval-history-other-owner")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := f.audit.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES(7,$1,true)", other.ID); err != nil {
		t.Fatal(err)
	}
	for _, caller := range []struct {
		actor *auth.User
		token string
	}{
		{nil, ""}, {f.actor, ""}, {f.actor, "unknown-session"}, {other, otherToken}, {f.actor, otherToken},
	} {
		if views, err := f.service.Approvals(ctx, caller.actor, caller.token, 8); err == nil || len(views) != 0 {
			t.Fatal("unauthorized caller read another owner's history", views, err)
		}
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE host_id=7 AND user_id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if views, err := f.service.Approvals(ctx, f.actor, currentToken, 8); err != nil || len(views) != 0 {
		t.Fatal("revoked resource was not omitted from the owner's approval list", views, err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES(7,$1,true)", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if views, err := f.service.Approvals(ctx, f.actor, currentToken, 8); err != nil || len(views) != 2 {
		t.Fatal("restored current resource grant did not restore terminal history", views, err)
	}
	if err := f.audit.RevokeSession(ctx, currentToken); err != nil {
		t.Fatal(err)
	}
	if views, err := f.service.Approvals(ctx, f.actor, currentToken, 8); err == nil || len(views) != 0 {
		t.Fatal("revoked login could read terminal history", views, err)
	}
}
