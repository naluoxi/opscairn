package operation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionReviewUsesOnlyToolBoundSteeringMessages(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	const adopted = "Update only review probe row 1 to value 2."
	const late = "late-authenticated-message-must-not-rewrite-old-approval"
	first, later, pending := f.ids.NewID(), f.ids.NewID(), f.ids.NewID()
	for _, item := range []struct {
		id              idgen.ID
		content, status string
	}{{first, adopted, "included"}, {later, late, "included"}, {pending, "not-adopted-private-input", "pending"}} {
		var applied any
		var included any
		if item.status == "included" {
			applied = f.turn
			included = "2026-10-29T00:00:00Z"
		}
		if _, err := f.db.Exec(`INSERT INTO ai_user_messages(id,conversation_id,user_id,session_hash,request_id,request_hash,target_turn_id,applied_turn_id,mode,content,status,included_at)
VALUES($1,$2,$3,'fixture-session',$4,$5,$6,$7,'steer',$8,$9,$10)`, item.id, f.conversation, f.actor.ID, fmt.Sprint(item.id), strings.Repeat("0", 64), f.turn, applied, item.content, item.status, included); err != nil {
			t.Fatal(err)
		}
	}
	request := operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=2 WHERE id=1"}
	raw, _ := json.Marshal(request)
	tool := f.ids.NewID()
	if _, err := f.db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,steering_through_id)
VALUES($1,$2,$3,'execute_sql','running',$4,$5)`, tool, f.turn, fmt.Sprint(tool), f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", tool), raw), first); err != nil {
		t.Fatal(err)
	}
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		if input.UserRequest != adopted {
			t.Errorf("review did not use the exact adopted user instruction: %q", input.UserRequest)
		}
		seen := false
		for _, message := range input.ConversationContext {
			if message.Content == late || message.Content == "not-adopted-private-input" {
				t.Error("review received a message outside the tool's sealed input boundary")
			}
			if message.Content == adopted {
				seen = message.Source == "authenticated_user" && message.MessageID == first && message.TurnID == f.turn
			}
		}
		if !seen {
			t.Error("review lost the source-linked authenticated steering input")
		}
		return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
	}
	outcome, err := f.execution.Execute(ctx, f.actor, f.token, f.conversation, tool, "execute_sql", raw, nil)
	if err != nil || outcome.Failed {
		t.Fatal("tool-bound operation did not complete", err, string(outcome.Data))
	}
	var value int
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 2 {
		t.Fatal("reviewed SQL did not persist", value, err)
	}
}
