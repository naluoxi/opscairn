package aichat

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
)

func TestAgentUpdateToolFeedback(t *testing.T) {
	outcome := safeToolError(fmt.Errorf("opening execution: %w", agentapi.ErrAgentUpdating))
	var result struct {
		Error map[string]string `json:"error"`
	}
	if !outcome.Failed || json.Unmarshal(outcome.Data, &result) != nil || result.Error["reason_code"] != "agent_updating" || result.Error["message"] != agentapi.ErrAgentUpdating.Error() {
		t.Fatal(string(outcome.Data))
	}
}
