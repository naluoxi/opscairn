package main

import (
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/monitoringwire"
	"google.golang.org/protobuf/proto"
)

// The sole Connect writer owns the dequeued message. Replace only its body,
// after system references, SMART deduplication and receipt tracking.
func compressMonitoringPayload(msg *agentv1.AgentMessage) {
	switch p := msg.GetPayload().(type) {
	case *agentv1.AgentMessage_Metrics:
		// Preserve the receive limit for the original envelope. Compress
		// checks the minimum again on the serialized body alone.
		if n := proto.Size(msg); n < monitoringwire.MinBytes || n > monitoringwire.MaxMetricBytes {
			return
		}
		data, err := proto.Marshal(p.Metrics)
		if err != nil {
			return
		}
		if frame := monitoringwire.Compress(data); frame != nil {
			msg.Payload = &agentv1.AgentMessage_MetricsZstd{MetricsZstd: frame}
		}
	case *agentv1.AgentMessage_SmartSnapshotJson:
		if len(p.SmartSnapshotJson) > diskhealth.MaxBytes {
			return
		}
		if frame := monitoringwire.Compress(p.SmartSnapshotJson); frame != nil {
			msg.Payload = &agentv1.AgentMessage_SmartSnapshotZstd{SmartSnapshotZstd: frame}
		}
	}
}
