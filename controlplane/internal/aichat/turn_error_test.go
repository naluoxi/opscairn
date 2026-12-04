package aichat

import (
	"errors"
	"fmt"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

func TestTurnErrorPresentation(t *testing.T) {
	for _, tc := range []struct {
		stored, visible string
		reason          TurnErrorReason
	}{
		{"", "", TurnErrorReason{}},
		{"本轮已停止，未自动重试", "", TurnErrorReason{ErrorCode: "turn_stopped"}},
		{"控制端重启，本轮已中断，未自动重试", turnRestarted, TurnErrorReason{ErrorCode: "panel_restarted"}},
		{"本轮保存失败，请刷新核实记录，未自动重试", turnSaveFailed, TurnErrorReason{ErrorCode: "turn_save_failed"}},
		{ErrRemote.Error() + "（HTTP 429）", ErrRemote.Error() + "（HTTP 429）", TurnErrorReason{ErrorCode: "model_request_failed", ErrorHTTPStatus: 429}},
		{"单次模型响应最多允许 32 次工具调用，请拆分任务后继续", "单次模型响应最多允许 32 次工具调用，请拆分任务后继续", TurnErrorReason{ErrorCode: "tool_call_limit", ErrorLimit: 32}},
		{ErrRemote.Error() + "（HTTP 503） diagnostic", turnFailed, TurnErrorReason{ErrorCode: "turn_failed"}},
		{"unknown private diagnostic", turnFailed, TurnErrorReason{ErrorCode: "turn_failed"}},
	} {
		turn := Turn{Error: tc.stored}
		turn.presentError()
		if turn.Error != tc.visible || turn.TurnErrorReason != tc.reason {
			t.Errorf("%q: got %q, %+v", tc.stored, turn.Error, turn.TurnErrorReason)
		}
	}
	if got := safeRunError(fmt.Errorf("private connection detail: %w", outboundproxy.ErrRoute)); got != outboundproxy.ErrRoute.Error() {
		t.Errorf("unexpected public proxy message %q", got)
	}
	if got := safeRunError(errors.New("unclassified internal diagnostic")); got != turnFailed {
		t.Errorf("unexpected public failure %q", got)
	}
}
