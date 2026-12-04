package operation

import (
	"errors"
	"fmt"
	"testing"
)

func TestExecutionErrorCodeRetainsSentinelCompatibility(t *testing.T) {
	err := fmt.Errorf("internal wrapper: %w", executionFailure("execution_busy", "执行会话正忙"))
	if !errors.Is(err, ErrExecution) || ExecutionErrorCode(err) != "execution_busy" {
		t.Fatal("typed detail broke existing error matching")
	}
	if ExecutionErrorMessage(err) != "执行会话正忙" {
		t.Fatal("internal wrapping context reached the public message")
	}
	if ExecutionErrorMessage(fmt.Errorf("secret: %w", ErrPending)) != ErrPending.Error() {
		t.Fatal("wrapped approval error exposed internal context")
	}
	if ExecutionErrorCode(ErrPending) != "approval_required" || ExecutionErrorCode(ErrOutcomeUnknown) != "outcome_unknown" {
		t.Fatal("approval and unknown outcome were conflated")
	}
}
