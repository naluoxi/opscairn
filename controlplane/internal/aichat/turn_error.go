package aichat

import (
	"errors"
	"regexp"
	"strconv"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

// TurnErrorReason contains only public, translatable information.
type TurnErrorReason struct {
	ErrorCode       string `json:"error_code,omitempty"`
	ErrorHTTPStatus int    `json:"error_http_status,omitempty"`
	ErrorLimit      int    `json:"error_limit,omitempty"`
}

const (
	turnStopped    = "本轮已停止"
	turnRestarted  = "控制端重启，本轮已中断"
	turnSaveFailed = "本轮保存失败，请刷新对话"
	turnFailed     = "工具运行或记录保存失败"
)

var publicTurnMessages = map[string]string{
	ErrInvalid.Error():                  "invalid_arguments",
	ErrUnavailable.Error():              "ai_unavailable",
	ErrBusy.Error():                     "ai_busy",
	ErrChanged.Error():                  "configuration_changed",
	ErrRemote.Error():                   "model_request_failed",
	ErrIncomplete.Error():               "model_response_incomplete",
	ErrLimit.Error():                    "ai_limit_exceeded",
	outboundproxy.ErrRoute.Error():      "model_proxy_failed",
	operation.ErrOutcomeUnknown.Error(): "outcome_unknown",
	aitools.ErrContextRevoked.Error():   "context_revoked",
	authz.ErrDenied.Error():             "access_denied",
	turnStopped:                         "turn_stopped",
	turnRestarted:                       "panel_restarted",
	turnSaveFailed:                      "turn_save_failed",
	turnFailed:                          "turn_failed",
	ErrLimit.Error() + "：当前输入已接近上下文上限，无法通过压缩历史解决":     "input_context_limit",
	ErrLimit.Error() + "：压缩后仍接近上下文上限，请减少输入或选择更大上下文模型": "compacted_context_limit",
	ErrLimit.Error() + "：历史图片体积过大，请新建会话":              "history_image_limit",
	ErrIncomplete.Error() + "：工具调用标识或参数不完整":           "model_tool_call_incomplete",
	ErrInvalid.Error() + "：该会话含图片，请选择支持图片的模型":         "history_images_unsupported",
	ErrInvalid.Error() + "：当前模型不支持图片，或图片超过4张":         "invalid_images",
	ErrInvalid.Error() + "：当前推理设置不在该模型声明的能力范围内，请重新选择": "invalid_reasoning",

	// Keep recognition of messages stored by previous Panel versions.
	turnStopped + "，未自动重试":            "turn_stopped",
	turnRestarted + "，未自动重试":          "panel_restarted",
	"本轮保存失败，请刷新核实记录，未自动重试":            "turn_save_failed",
	"本轮保存失败，请刷新核实记录":                  "turn_save_failed",
	"工具运行或记录保存失败，请先核实执行状态":            "turn_failed",
	"执行结果未知":                          "outcome_unknown",
	"模型响应不完整，请核实本轮状态后继续":              "model_response_incomplete",
	"模型响应不完整，请核实本轮状态后继续：工具调用标识或参数不完整": "model_tool_call_incomplete",
}

var (
	modelHTTPMessage = regexp.MustCompile("^" + regexp.QuoteMeta(ErrRemote.Error()) + `（HTTP ([1-5][0-9]{2})）$`)
	toolLimitMessage = regexp.MustCompile(`^单次模型响应最多允许 ([1-9][0-9]{0,8}) 次工具调用，请拆分任务后继续$`)
)

// DescribeTurnError recognizes the complete public messages stored in ai_turns.error.
// The same projection serves new completions and older history without changing stored rows.
func DescribeTurnError(message string) TurnErrorReason {
	if code := publicTurnMessages[message]; code != "" {
		return TurnErrorReason{ErrorCode: code}
	}
	if match := modelHTTPMessage.FindStringSubmatch(message); match != nil {
		status, _ := strconv.Atoi(match[1])
		return TurnErrorReason{ErrorCode: "model_request_failed", ErrorHTTPStatus: status}
	}
	if match := toolLimitMessage.FindStringSubmatch(message); match != nil {
		limit, _ := strconv.Atoi(match[1])
		return TurnErrorReason{ErrorCode: "tool_call_limit", ErrorLimit: limit}
	}
	return TurnErrorReason{}
}

func safeRunError(err error) string {
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		message := cause.Error()
		if DescribeTurnError(message).ErrorCode != "" {
			return message
		}
	}
	return turnFailed
}

func (t *Turn) presentError() {
	if t.Error == "" {
		return
	}
	t.TurnErrorReason = DescribeTurnError(t.Error)
	switch t.ErrorCode {
	case "turn_stopped":
		t.Error = "" // The localized status already identifies the stopped turn.
	case "panel_restarted":
		t.Error = turnRestarted
	case "turn_save_failed":
		t.Error = turnSaveFailed
	case "outcome_unknown":
		t.Error = operation.ErrOutcomeUnknown.Error()
	case "model_response_incomplete":
		t.Error = ErrIncomplete.Error()
	case "model_tool_call_incomplete":
		t.Error = ErrIncomplete.Error() + "：工具调用标识或参数不完整"
	case "", "turn_failed":
		t.Error, t.ErrorCode = turnFailed, "turn_failed"
	}
}
