package operation

import (
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
)

type executionError struct {
	code    string
	message string
	cause   error
}

func (e *executionError) Error() string { return e.message }
func (e *executionError) Unwrap() error {
	if e.cause != nil {
		return e.cause
	}
	return ErrExecution
}

func executionFailure(code, message string) error {
	return &executionError{code: code, message: message}
}

// ExecutionErrorMessage returns only the public detail, excluding any internal
// wrapping context while preserving the specific validation or approval cause.
func ExecutionErrorMessage(err error) string {
	var detail *executionError
	if errors.As(err, &detail) {
		return detail.message
	}
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		return agentapi.ErrAgentUpdating.Error()
	}
	if errors.Is(err, ErrPending) {
		return ErrPending.Error()
	}
	return ErrExecution.Error()
}

// ExecutionErrorCode does not expose driver errors or internal diagnostics.
// Wrapped execution errors still match ErrExecution for existing callers.
func ExecutionErrorCode(err error) string {
	var detail *executionError
	if errors.As(err, &detail) {
		return detail.code
	}
	switch {
	case errors.Is(err, ErrPending):
		return "approval_required"
	case errors.Is(err, ErrOutcomeUnknown):
		return "outcome_unknown"
	case errors.Is(err, agentapi.ErrAgentUpdating):
		return "agent_updating"
	case errors.Is(err, ErrExecution):
		return "execution_invalid"
	case errors.Is(err, agentapi.ErrExecutionAgentOffline):
		return "agent_offline"
	case errors.Is(err, agentapi.ErrExecutionUnsupported):
		return "execution_unsupported"
	case errors.Is(err, agentapi.ErrExecutionInstance):
		return "agent_instance_changed"
	case errors.Is(err, agentapi.ErrExecutionResponse):
		return "execution_response_mismatch"
	default:
		return "execution_failed"
	}
}
