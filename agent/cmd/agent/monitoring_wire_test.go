package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/monitoringwire"
	"google.golang.org/protobuf/proto"
)

func TestMonitoringCompressionPreservesReferences(t *testing.T) {
	hello := helloMessage(&agentState{}, 1).GetHello()
	if !slices.Contains(hello.Capabilities, monitoringwire.Capability) {
		t.Fatal("missing monitoring compression capability")
	}
	now := time.Now()
	system := &agentv1.SystemInfo{Hostname: "sample"}
	sender := systemInfoSender{enabled: true}
	for seq := int64(2); seq <= 3; seq++ {
		details := &agentv1.HostDetails{System: system, TcpConnectionCount: proto.Uint32(0)}
		for i := range 32 {
			details.Networks = append(details.Networks, &agentv1.NetworkStats{
				Name: fmt.Sprintf("bridge-%d", i), Addresses: []string{fmt.Sprintf("192.0.2.%d/24", i+1)},
				BytesSent: uint64(i + 1), RecvRate: proto.Float64(float64(i)),
			})
		}
		m := &agentv1.HostMetrics{AgentId: "agent", UnixTime: now.Unix(), Details: details}
		sender.prepare(m, seq, now)
		msg := &agentv1.AgentMessage{Sequence: seq, Payload: &agentv1.AgentMessage_Metrics{Metrics: m}}
		compressMonitoringPayload(msg)
		data, err := monitoringwire.Decompress(msg.GetMetricsZstd(), monitoringwire.MaxMetricBytes)
		if err != nil {
			t.Fatal(err)
		}
		var restored agentv1.HostMetrics
		if err := proto.Unmarshal(data, &restored); err != nil {
			t.Fatal(err)
		}
		if msg.Sequence != seq || !proto.Equal(m, &restored) {
			t.Fatal("changed sequence or metric details")
		}
		if seq == 3 && (restored.SystemInfoRef != 2 || restored.Details.System != nil) {
			t.Fatal("lost the acknowledged reference")
		}
		sender.confirm(&agentv1.ControlMessage{Sequence: seq, Payload: &agentv1.ControlMessage_Ack{
			Ack: &agentv1.Ack{Sequence: seq, Accepted: true},
		}})
	}
}

func TestMonitoringCompressionPreservesSMARTReceipt(t *testing.T) {
	now := time.Now()
	sample := diskhealth.Snapshot{PolicyRevision: 1, CollectionSequence: 1, SampledAt: now, Disks: make([]diskhealth.Disk, 4)}
	var snapshots smartSnapshotSync
	upload, ok := snapshots.prepare(t.Context(), sample, now, true)
	if !ok {
		t.Fatal("initial upload missing")
	}
	out := make(chan *agentv1.AgentMessage, 1)
	var pending smartReceipt
	pending.send(out, 23, upload)
	msg := <-out
	compressMonitoringPayload(msg)
	data, err := monitoringwire.Decompress(msg.GetSmartSnapshotZstd(), diskhealth.MaxBytes)
	if err != nil || msg.Sequence != 23 || !bytes.Equal(data, upload.data) {
		t.Fatalf("changed SMART bytes or sequence: %v", err)
	}
	pending.confirm(smartStored(23))
	if _, ok := snapshots.prepare(t.Context(), sample, now.Add(time.Second), true); ok {
		t.Fatal("committed SMART snapshot was sent again")
	}
}

func TestMonitoringCompressionBypass(t *testing.T) {
	large := strings.Repeat("a", monitoringwire.MinBytes*2)
	// Even if the body fits, compression must not bypass the gRPC limit
	// when the envelope's sequence and field tags push it over the edge.
	oversize := &agentv1.HostMetrics{AgentId: strings.Repeat("x", monitoringwire.MaxMetricBytes-5)}
	for _, msg := range []*agentv1.AgentMessage{
		{Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{AgentId: large}}},
		{Payload: &agentv1.AgentMessage_TerminalOutput{TerminalOutput: &agentv1.TerminalOutput{Data: []byte(large)}}},
		{Payload: &agentv1.AgentMessage_SmartLeaseRequest{SmartLeaseRequest: &agentv1.SmartLeaseRequest{RequestId: large}}},
		{Payload: &agentv1.AgentMessage_SmartSnapshotJson{SmartSnapshotJson: []byte(large[:monitoringwire.MinBytes-1])}},
		{Payload: &agentv1.AgentMessage_Metrics{Metrics: &agentv1.HostMetrics{AgentId: "small"}}},
		{Payload: &agentv1.AgentMessage_Metrics{Metrics: &agentv1.HostMetrics{AgentId: large + "\xff"}}},
		{Sequence: 7, Payload: &agentv1.AgentMessage_Metrics{Metrics: oversize}},
	} {
		original := msg.Payload
		compressMonitoringPayload(msg)
		if msg.Payload != original {
			t.Fatalf("unexpected compression of %T", original)
		}
	}
}
