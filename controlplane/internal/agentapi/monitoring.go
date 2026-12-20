package agentapi

import (
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/monitoringwire"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func decodeMetrics(msg *agentv1.AgentMessage, negotiated bool) *agentv1.HostMetrics {
	if metrics := msg.GetMetrics(); metrics != nil || !negotiated {
		return metrics
	}
	frame := msg.GetMetricsZstd()
	data, err := monitoringwire.Decompress(frame, monitoringwire.MaxMetricBytes)
	if err != nil {
		return nil
	}
	// Preserve the gRPC limit for the entire original envelope. Both payload
	// tags occupy one byte, only the length prefix and body change.
	envelope := proto.Size(msg) - protowire.SizeBytes(len(frame))
	if envelope+protowire.SizeBytes(len(data)) > monitoringwire.MaxMetricBytes {
		return nil
	}
	var metrics agentv1.HostMetrics
	if err := proto.Unmarshal(data, &metrics); err != nil {
		return nil
	}
	return &metrics
}

func decodeSmartSnapshot(msg *agentv1.AgentMessage, negotiated bool) []byte {
	if data := msg.GetSmartSnapshotJson(); data != nil || !negotiated {
		return data
	}
	data, err := monitoringwire.Decompress(msg.GetSmartSnapshotZstd(), diskhealth.MaxBytes)
	if err != nil {
		return nil
	}
	return data
}
