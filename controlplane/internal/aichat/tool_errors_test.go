package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestToolAuditStatusPreservesUnknownExecutionOutcomes(t *testing.T) {
	for _, tc := range []struct {
		status  string
		stopped bool
		err     error
		want    string
	}{
		{"failed", true, nil, "unknown"},
		{"completed", true, nil, "unknown"},
		{"failed", false, fmt.Errorf("execution: %w", operation.ErrOutcomeUnknown), "unknown"},
		{"failed", false, operation.ErrExecution, "failed"},
		{"failed", false, nil, "failed"},
		{"completed", false, nil, "completed"},
	} {
		if got := toolAuditStatus(tc.status, tc.stopped, tc.err); got != tc.want {
			t.Errorf("status=%s stopped=%t err=%v: got %s, want %s", tc.status, tc.stopped, tc.err, got, tc.want)
		}
	}
}

func TestToolErrorsAddSpecificCodesWithoutBreakingEnvelope(t *testing.T) {
	for _, item := range []struct {
		err          error
		code, reason string
	}{
		{operation.ErrPending, "execution_refused", "approval_required"},
		{operation.ErrExecution, "execution_refused", "execution_invalid"},
		{context.Canceled, "timeout", "cancelled"},
		{context.DeadlineExceeded, "timeout", "deadline_exceeded"},
		{fmt.Errorf("password=must-not-leak: %w", operation.ErrExecution), "execution_refused", "execution_invalid"},
		{fmt.Errorf("password=must-not-leak: %w", aitools.ErrInvalid), "invalid_arguments", ""},
		{aitools.ErrResultTooLarge, "unavailable", "result_too_large"},
		{agentapi.ErrExecutionAgentOffline, "unavailable", "agent_offline"},
		{agentapi.ErrExecutionUnsupported, "unavailable", "execution_unsupported"},
		{agentapi.ErrExecutionInstance, "unavailable", "agent_instance_changed"},
		{agentapi.ErrExecutionResponse, "unavailable", "execution_response_mismatch"},
		{errors.New("password=must-not-leak"), "unavailable", ""},
	} {
		out := safeToolError(item.err)
		var response struct {
			Error map[string]string `json:"error"`
		}
		if json.Unmarshal(out.Data, &response) != nil || !out.Failed {
			t.Fatal("existing error envelope changed")
		}
		if response.Error["code"] != item.code || response.Error["reason_code"] != item.reason || response.Error["message"] == "" {
			t.Fatalf("unexpected error result: %s", out.Data)
		}
		if strings.Contains(response.Error["message"], "password=must-not-leak") {
			t.Fatal("internal diagnostic reached the model")
		}
		if errors.Is(item.err, aitools.ErrResultTooLarge) && response.Error["message"] != aitools.ErrResultTooLarge.Error() {
			t.Fatal("result limit recovery guidance was lost")
		}
	}
}
