package operation_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestExecutionReviewKeepsOldRestrictionsAndProjectsHistory(t *testing.T) {
	f := newApprovalReviewFixture(t)
	for n := 12; n > 0; n-- {
		content := fmt.Sprintf("Inspect test service %d.", n)
		if n == 12 {
			content = "Only change the test database. Example password=密码。之后禁止修改生产库。"
		}
		reply := "1. Restart the old service\n2. Stop the old service"
		if n == 1 {
			reply = "The inspection completed."
		}
		if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,output,status)
VALUES($1,$2,$3,$4,$5,'completed')`, int64(f.turn)-1-int64(n), f.conversation, f.actor.ID, content, reply); err != nil {
			t.Fatal(err)
		}
	}
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		if len(input.HistoryGaps) != 0 || len(input.ConversationContext) != 13 || input.UserRequestTurnID != f.turn {
			return operation.ReviewResult{}, fmt.Errorf("lost available user history: count=%d gaps=%v", len(input.ConversationContext), input.HistoryGaps)
		}
		first := input.ConversationContext[0]
		if first.Source != "authenticated_user_redacted" || first.Content != "Only change the test database. Example password=[REDACTED]。之后禁止修改生产库。" {
			return operation.ReviewResult{}, errors.New("historical format value crossed boundary or constraint was lost")
		}
		for _, message := range input.ConversationContext {
			if message.Role != "user" {
				return operation.ReviewResult{}, errors.New("unrelated assistant options were sent to the reviewer")
			}
		}
		return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
	}
	result, err := f.execute(context.Background(), "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
		if view.ReviewStatus == "failed" || view.ReviewStatus == "ask" {
			return errors.New("complete user history did not qualify for the independent review")
		}
		return nil
	})
	if err != nil || result.Failed || f.reviewer.calls.Load() != 1 {
		t.Fatal("historical installation instructions blocked an independent task", err)
	}
}

func TestExecutionReviewAdjacentNaturalLanguageChoice(t *testing.T) {
	for _, tc := range []struct {
		answer, choices string
		manual          bool
	}{
		{"选第二个，完成后告诉我结果", "1. 查看测试库\n\n2. 更新测试库\n\n您选哪个？", false},
		{"按 B 做，只告诉我结果", "以下两项都作用于 CT162\n\nA. 查看内核名称\nB. 查看系统版本\n\n选好哪一项后告诉我，我再通过 Agent 在 `/` 下执行这项只读检查。", false},
		{"检查第二项", "A. 检查内核\nB. 检查系统版本\n\n以上两项均为只读，且仍使用原 Agent、目录为 `/`。请先选好其中一项再告诉我，我再提交执行；现在我在等你选择，不会先行运行任何命令。", false},
		{"我想要 B 那种", "A. 查看测试库\nB. 更新测试库", false},
		{"继续", "1. 更新测试库\n2. 更新生产库", true},
		{"选第二个，完成后告诉我结果", "A. 查看测试库\nB. 更新测试库\n\nA. 保留生产库\nB. 清理生产库", true},
	} {
		t.Run(tc.answer+fmt.Sprint(tc.manual), func(t *testing.T) {
			f := newApprovalReviewFixture(t)
			if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,output,status)
VALUES($1,$2,$3,'Give me two options for the test database.',$4,'completed')`, f.turn-1, f.conversation, f.actor.ID, tc.choices); err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.Exec("UPDATE ai_turns SET input=$1 WHERE id=$2", tc.answer, f.turn); err != nil {
				t.Fatal(err)
			}
			f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
				if input.UserRequest != tc.answer || (len(input.HistoryGaps) != 0) != tc.manual {
					t.Errorf("answer was disassociated from adjacent question: %v", input.HistoryGaps)
				}
				if !tc.manual && (len(input.ConversationContext) != 3 || input.ConversationContext[1].Content != strings.ReplaceAll(tc.choices, "\n\n", "\n")) {
					t.Error("natural-language choice lost complete options")
				}
				return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
			}
			ctx := context.Background()
			result, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
				if view.ReviewStatus == "failed" {
					return errors.New("review unexpectedly failed")
				}
				if view.ReviewStatus == "ask" {
					return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
				}
				return nil
			})
			if f.reviewer.calls.Load() != 1 || (tc.manual && !errors.Is(err, operation.ErrPending)) || (!tc.manual && (err != nil || result.Failed)) {
				t.Fatal("incorrect manual/automatic routing", err)
			}
		})
	}
}

func TestExecutionReviewMissingOriginDoesNotAdoptUnrelatedRequest(t *testing.T) {
	f := newApprovalReviewFixture(t)
	if _, err := f.db.Exec("UPDATE ai_turns SET status='completed' WHERE id=$1", f.turn); err != nil {
		t.Fatal(err)
	}
	f.turn = f.ids.NewID()
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status,source)
VALUES($1,$2,$3,'An old execution completed.','running','execution')`, f.turn, f.conversation, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		if input.UserRequest != "" || input.UserRequestTurnID != 0 || len(input.HistoryGaps) != 1 || input.HistoryGaps[0] != "origin_unavailable" {
			t.Error("unbound completion adopted an unrelated user request")
		}
		return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
	}
	ctx := context.Background()
	_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
		if view.ReviewStatus == "ask" {
			return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
		}
		if view.ReviewStatus == "failed" {
			return errors.New("missing origin did not reach advisory review")
		}
		return nil
	})
	if !errors.Is(err, operation.ErrPending) || f.reviewer.calls.Load() != 1 {
		t.Fatal("unknown origin granted automatic permission", err)
	}
}

func TestExecutionReviewExactRequestLeavesInsufficientChoiceBudget(t *testing.T) {
	f := newApprovalReviewFixture(t)
	exact := "我想要 B 那种，完成后告诉我结果。" + strings.Repeat("x", 17*1024)
	if _, err := f.db.Exec("UPDATE ai_turns SET input=$2 WHERE id=$1", f.turn, exact); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,output,status)
VALUES($1,$2,$3,'Give two options.','A. Leave unchanged
B. Update the row','completed')`, f.turn-1, f.conversation, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		if input.UserRequest != exact || len(input.HistoryGaps) != 1 || input.HistoryGaps[0] != "budget" {
			t.Error("choice context was silently skipped or exact request was truncated")
		}
		return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
	}
	ctx := context.Background()
	_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
		if view.ReviewStatus == "ask" {
			return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
		}
		if view.ReviewStatus == "failed" {
			return errors.New("intact current request should still receive advice")
		}
		return nil
	})
	if !errors.Is(err, operation.ErrPending) || f.reviewer.calls.Load() != 1 {
		t.Fatal("omitted choice context granted automatic permission", err)
	}
}
