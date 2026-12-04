package agentapi

import "testing"

func TestSmartStopConfirmationRequiresCurrentRevision(t *testing.T) {
	h := NewHub()
	if state := h.SmartPolicyState("missing", false, 3); state != "unconfirmed" {
		t.Fatal(state)
	}
	h.conns["legacy"] = &agentConn{smartCapable: true}
	if state := h.SmartPolicyState("legacy", false, 3); state != "policy_unsupported" {
		t.Fatal(state)
	}
	c := &agentConn{smartCapable: true, smartPolicyCapable: true, smartRevision: 1, smartEnabled: false}
	h.conns["new"] = c
	if state := h.SmartPolicyState("new", false, 3); state != "pending" {
		t.Fatal("old stop ACK accepted", state)
	}
	c.smartRevision = 3
	if state := h.SmartPolicyState("new", false, 3); state != "stopped" {
		t.Fatal(state)
	}
}
