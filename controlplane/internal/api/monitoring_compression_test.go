package api

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/monitoringwire"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestCompressedMetricStream(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := monitoringClient(t, f)
	stream, allowed := monitoringStream(t, ctx, client, f)
	if slices.Contains(allowed, monitoringwire.Capability) {
		t.Fatal("enabled compression without negotiation")
	}
	info := &agentv1.SystemInfo{Hostname: "node"}
	details := &agentv1.HostDetails{
		System:             info,
		Disks:              []*agentv1.DiskStats{{Mountpoint: strings.Repeat("/disk", 250), Total: 1234}},
		TcpConnectionCount: proto.Uint32(0),
	}
	metrics := &agentv1.HostMetrics{CpuUsage: 23, Details: details}
	send := func(seq int64, accepted, needSystem bool) {
		t.Helper()
		body, err := proto.Marshal(metrics)
		if err != nil {
			t.Fatal(err)
		}
		frame := monitoringwire.Compress(body)
		if frame == nil {
			t.Fatal("test message was not compressed")
		}
		ack := monitoringAck(t, stream, &agentv1.AgentMessage{
			Sequence: seq, Payload: &agentv1.AgentMessage_MetricsZstd{MetricsZstd: frame},
		})
		if ack.Accepted != accepted || ack.NeedSystemInfo != needSystem {
			t.Fatalf("unexpected metric ACK %v", ack)
		}
	}
	send(1, false, false)
	stream, allowed = monitoringStream(t, ctx, client, f, agentv1.SystemInfoCapability, monitoringwire.Capability)
	if !slices.Contains(allowed, monitoringwire.Capability) {
		t.Fatal("missing monitoring compression capability")
	}
	send(1, true, false)
	metrics.SystemInfoRef, details.System = 1, nil
	details.Disks[0].Filesystem = "bad\x00fs"
	send(2, false, false)
	details.Disks[0].Filesystem = "ext4"
	send(3, true, false)
	if monitoringAck(t, stream, &agentv1.AgentMessage{
		Sequence: 3, Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{}},
	}).Accepted {
		t.Fatal("heartbeat replayed a compressed metric sequence")
	}
	if monitoringAck(t, stream, &agentv1.AgentMessage{
		Sequence: 4, Payload: &agentv1.AgentMessage_MetricsZstd{MetricsZstd: []byte("broken")},
	}).Accepted {
		t.Fatal("accepted corrupt data")
	}
	hosts, err := f.metrics.ListHosts(ctx, time.Minute)
	if err != nil || len(hosts) != 1 || hosts[0].LatestMetric == nil {
		t.Fatal("missing latest sample", err)
	}
	expected := proto.Clone(details).(*agentv1.HostDetails)
	expected.System = info
	var current agentv1.HostDetails
	if err := protojson.Unmarshal(hosts[0].LatestMetric.Details, &current); err != nil || !proto.Equal(&current, expected) {
		t.Fatal("reference or dynamic details not restored", err)
	}
	stream, _ = monitoringStream(t, ctx, client, f, monitoringwire.Capability, agentv1.SystemInfoCapability)
	send(5, true, true)
	stream, _ = monitoringStream(t, ctx, client, f)
	metrics.SystemInfoRef = 0
	send(6, false, false)
	if !monitoringAck(t, stream, &agentv1.AgentMessage{
		Sequence: 7, Payload: &agentv1.AgentMessage_Metrics{Metrics: metrics},
	}).Accepted {
		t.Fatal("legacy uncompressed metrics failed after reconnect")
	}
	if err := f.metrics.DrainMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_samples").Scan(&count); err != nil || count != 4 {
		t.Fatal("unexpected stored sample count", count, err)
	}
}

func TestCompressedSmartStream(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := monitoringClient(t, f)
	var revision int64
	if err := f.db.QueryRow("UPDATE hosts SET smart_enabled=true WHERE id=$1 RETURNING smart_revision", f.host.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	stream, _ := monitoringStream(t, ctx, client, f, monitoringwire.Capability)
	upload := func(seq int64, size int, accepted, stored bool) {
		t.Helper()
		body, err := json.Marshal(diskhealth.Snapshot{
			Status: "ok", CollectionSequence: 1, SampledAt: time.Now().UTC(), PolicyRevision: revision,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Legal JSON whitespace lets the same snapshot exercise both size boundaries.
		frame := monitoringwire.Compress(append(body, bytes.Repeat([]byte(" "), size-len(body))...))
		if frame == nil {
			t.Fatal("test snapshot was not compressed")
		}
		ack := monitoringAck(t, stream, &agentv1.AgentMessage{
			Sequence: seq, Payload: &agentv1.AgentMessage_SmartSnapshotZstd{SmartSnapshotZstd: frame},
		})
		if ack.Accepted != accepted || ack.SmartStored != stored {
			t.Fatalf("unexpected SMART ACK %v", ack)
		}
	}
	upload(1, 2048, false, false) // Compression alone does not grant SMART.
	caps := []string{diskhealth.Capability, diskhealth.LeaseCapability, diskhealth.ObservationSequenceCapability, diskhealth.SnapshotSyncCapability}
	stream, _ = monitoringStream(t, ctx, client, f, caps...)
	upload(2, 2048, false, false)
	stream, _ = monitoringStream(t, ctx, client, f, append(caps, monitoringwire.Capability)...)
	upload(3, diskhealth.MaxBytes+1, false, false)
	upload(4, diskhealth.MaxBytes, true, true)
	upload(5, 2048, true, false) // Same collection sequence.
}
