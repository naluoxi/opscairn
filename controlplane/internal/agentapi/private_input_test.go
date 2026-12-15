package agentapi

import (
	"errors"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
)

func TestPrivateInputRequiresDedicatedCapabilityAndInstance(t *testing.T) {
	h := NewHub()
	c := &agentConn{agentID: "fixture", executionCapable: true, managementCapable: true, executionInstance: "new"}
	h.RegisterConn(c)
	req := execution.Request{Action: "manage", Instance: "new", Management: &execution.ManagementRequest{Kind: "private_input"}}
	if _, err := h.ExchangeExecution(t.Context(), c.agentID, req); !errors.Is(err, ErrExecutionUnsupported) {
		t.Fatal("legacy agent accepted input", err)
	}
	c.privateInputCapable = true
	req.Instance = "old"
	if _, err := h.ExchangeExecution(t.Context(), c.agentID, req); !errors.Is(err, ErrExecutionInstance) {
		t.Fatal("input switched agent instances", err)
	}
}
