package agentapi

import (
	"context"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

// Read the current DB policy on every renewal; database failure never grants a lease.
func (s *Server) renewSmartPolicy(ctx context.Context, conn *agentConn) {
	tick := time.NewTicker(diskhealth.LeaseInterval)
	defer tick.Stop()
	for {
		query, cancel := context.WithTimeout(ctx, 2*time.Second)
		enabled, revision, err := s.metrics.SmartPolicy(query, conn.agentID)
		cancel()
		if err != nil {
			enabled = false
		}
		now := time.Now()
		policy := &agentv1.SmartPolicy{Enabled: enabled, Revision: revision, IssuedAtUnixMs: now.UnixMilli(), ExpiresAtUnixMs: now.Add(diskhealth.LeaseDuration).UnixMilli()}
		if conn.sendCtrlContext(ctx, &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_SmartPolicy{SmartPolicy: policy}}) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) respondSmartLeases(ctx context.Context, conn *agentConn, requests <-chan *agentv1.SmartLeaseRequest) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			query, cancel := context.WithTimeout(ctx, 2*time.Second)
			enabled, revision, err := s.metrics.SmartPolicy(query, conn.agentID)
			cancel()
			if err != nil {
				continue
			}
			lease := &agentv1.SmartLease{RequestId: request.GetRequestId(), Enabled: enabled, Revision: revision}
			if enabled {
				lease.TtlMs = uint32(diskhealth.LeaseDuration.Milliseconds())
			}
			message := &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_SmartLease{SmartLease: lease}}
			if conn.sendCtrlContext(ctx, message) != nil {
				return
			}
		}
	}
}

func (h *Hub) SmartPolicyState(agentID string, enabled bool, revision int64) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.conns[agentID]
	if c == nil {
		return "unconfirmed"
	}
	if !c.smartPolicyCapable {
		return "policy_unsupported"
	}
	if c.smartRevision != revision || c.smartEnabled != enabled {
		return "pending"
	}
	if enabled {
		return "collecting"
	}
	return "stopped"
}
