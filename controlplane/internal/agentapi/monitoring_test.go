package agentapi

import (
	"bytes"
	"strings"
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/monitoringwire"
	"google.golang.org/protobuf/proto"
)

func TestCompressedMetricEnvelopeLimit(t *testing.T) {
	metrics := &agentv1.HostMetrics{AgentId: strings.Repeat("a", monitoringwire.MaxMetricBytes)}
	msg := &agentv1.AgentMessage{Sequence: 128, Payload: &agentv1.AgentMessage_Metrics{Metrics: metrics}}
	overhead := proto.Size(msg) - len(metrics.AgentId)
	metrics.AgentId = metrics.AgentId[:monitoringwire.MaxMetricBytes-overhead]
	body, err := proto.Marshal(metrics)
	if err != nil || proto.Size(msg) != monitoringwire.MaxMetricBytes {
		t.Fatal("invalid boundary fixture", err)
	}
	msg.Payload = &agentv1.AgentMessage_MetricsZstd{MetricsZstd: monitoringwire.Compress(body)}
	if !proto.Equal(decodeMetrics(msg, true), metrics) {
		t.Fatal("rejected a metric exactly at the receive limit")
	}
	msg.Sequence = 1 << 14 // One additional varint byte in the original envelope.
	if decodeMetrics(msg, true) != nil {
		t.Fatal("compressed body bypassed the envelope limit")
	}
}

func TestCompressedMetricRequiresValidProto(t *testing.T) {
	frame := monitoringwire.Compress(bytes.Repeat([]byte{0xff}, monitoringwire.MinBytes))
	msg := &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_MetricsZstd{MetricsZstd: frame}}
	if frame == nil || decodeMetrics(msg, true) != nil {
		t.Fatal("expected valid compression with an invalid metric")
	}
}
