package main

import (
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

// The collector publishes a new immutable SystemInfo on each refresh. Keep
// only the latest full report on this Connect, even if its ACK never arrives.
type systemInfoSender struct {
	enabled   bool
	confirmed bool
	info      *agentv1.SystemInfo
	sequence  int64
	sentAt    time.Time
}

func (s *systemInfoSender) prepare(m *agentv1.HostMetrics, seq int64, now time.Time) {
	if !s.enabled {
		return
	}
	info := m.GetDetails().GetSystem()
	if info != nil && info == s.info && s.confirmed && now.Sub(s.sentAt) < 5*time.Minute {
		m.Details.System = nil
		m.SystemInfoRef = s.sequence
		return
	}
	s.info, s.sequence, s.sentAt = info, seq, now
	s.confirmed = false
}

func (s *systemInfoSender) confirm(msg *agentv1.ControlMessage) {
	ack := msg.GetAck()
	if s.info == nil || ack.GetSequence() != msg.GetSequence() || msg.GetSequence() < s.sequence {
		return
	}
	if ack.GetNeedSystemInfo() {
		s.info = nil
		s.confirmed = false
	} else if ack.GetSequence() == s.sequence {
		s.confirmed = ack.GetAccepted()
	}
}
