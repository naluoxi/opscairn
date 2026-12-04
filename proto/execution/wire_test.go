package execution

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBackgroundWirePreservesLegacyEncoding(t *testing.T) {
	legacy := Request{Action: "run", Instance: "instance", Session: "session", Sequence: 1, Command: "pwd"}
	raw, err := json.Marshal(legacy)
	if err != nil || strings.Contains(string(raw), "execution_id") || strings.Contains(string(raw), "wait_ms") {
		t.Fatalf("optional fields changed legacy wire: %s (%v)", raw, err)
	}
	legacy.ExecutionID, legacy.WaitMS = "operation-1", 1
	raw, err = json.Marshal(legacy)
	var decoded Request
	if err != nil || json.Unmarshal(raw, &decoded) != nil || decoded != legacy {
		t.Fatalf("background request identity did not round-trip: %s (%v)", raw, err)
	}
	if Capability != "shell-execution-v1" || BackgroundCapability != "shell-execution-v2" {
		t.Fatal("background execution must not be mistaken for the legacy capability")
	}
	response := Response{Instance: "instance", Session: "session", ExecutionID: legacy.ExecutionID, Cancelled: true}
	raw, err = json.Marshal(response)
	var returned Response
	if err != nil || json.Unmarshal(raw, &returned) != nil || returned.ExecutionID != legacy.ExecutionID || !returned.Cancelled {
		t.Fatalf("cancellation confirmation did not round-trip: %s (%v)", raw, err)
	}
}
