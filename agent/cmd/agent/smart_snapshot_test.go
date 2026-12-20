package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func smartStored(seq int64) *agentv1.ControlMessage {
	return &agentv1.ControlMessage{
		Sequence: seq,
		Payload: &agentv1.ControlMessage_Ack{Ack: &agentv1.Ack{
			Sequence: seq, Accepted: true, SmartStored: true,
		}},
	}
}

func TestSmartPollTimeHandlesJitterAndSkippedTicks(t *testing.T) {
	start := time.Now()
	first := smartPollTime(start, start.Add(5*time.Second+time.Nanosecond))
	// Miss several ticks. The elapsed interval still follows the schedule.
	before := smartPollTime(start, start.Add(60*time.Second+time.Nanosecond))
	due := smartPollTime(start, start.Add(65*time.Second-time.Nanosecond))
	if before.Sub(first) != 55*time.Second || due.Sub(first) != time.Minute {
		t.Fatalf("unexpected resync timing: before=%v due=%v", before.Sub(first), due.Sub(first))
	}
}

func TestSmartSnapshotChangesAndResync(t *testing.T) {
	at := time.Now().UTC()
	temp := "40"
	sample := diskhealth.Snapshot{
		Status: "ok", PolicyRevision: 1, SamplingVersion: "v1",
		Disks: []diskhealth.Disk{{
			ID: "disk", FullSequence: 1, TemperatureSequence: 1, SampledAt: &at,
			Metrics: map[string]diskhealth.Value{"temperature": {Value: &temp}},
		}},
	}
	var snapshots smartSnapshotSync
	var pending smartReceipt
	out := make(chan *agentv1.AgentMessage, 1)
	check := func(elapsed time.Duration, want bool) {
		t.Helper()
		sample.CollectionSequence++
		sample.SampledAt = at.Add(elapsed)
		upload, ok := snapshots.prepare(t.Context(), sample, sample.SampledAt, true)
		if ok != want {
			t.Fatalf("poll %d: send=%t, want %t", sample.CollectionSequence, ok, want)
		}
		if !ok {
			return
		}
		seq := sample.CollectionSequence + 100
		pending.send(out, seq, upload)
		var wire diskhealth.Snapshot
		if err := json.Unmarshal((<-out).GetSmartSnapshotJson(), &wire); err != nil ||
			wire.CollectionSequence != sample.CollectionSequence || !wire.SampledAt.Equal(sample.SampledAt) ||
			len(wire.Disks) != len(sample.Disks) {
			t.Fatalf("lost wire data: %+v, %v", wire, err)
		}
		pending.confirm(smartStored(seq))
	}
	check(0, true)
	check(5*time.Second, false)
	check(time.Minute-time.Nanosecond, false)
	check(time.Minute, true)
	check(65*time.Second, false)
	sample.Disks[0].TemperatureSequence = 6 // Another actual read of 40°C.
	check(70*time.Second, true)
	sample.Disks[0].FullSequence = 7
	check(75*time.Second, true)
	temp = "42" // A cached value changed through a shared pointer.
	check(80*time.Second, true)
	sample.Disks[0].Metrics["temperature"] = diskhealth.Value{Status: "unavailable"}
	check(85*time.Second, true)
	sample.Disks[0].Stale = true
	check(90*time.Second, true)
	sample.Disks[0].Status = "sleeping"
	check(95*time.Second, true)
	sample.Disks[0].ID = "replacement"
	check(100*time.Second, true)
	sample.Disks = nil
	check(105*time.Second, true)
	sample.Status, sample.Code = "unavailable", "discovery_failed"
	check(110*time.Second, true)
	check(115*time.Second, false)
	sample.SamplingVersion = "v2"
	check(120*time.Second, true)
	sample.PolicyRevision++
	check(125*time.Second, true)
}

func TestSmartSnapshotRequiresMatchingCommit(t *testing.T) {
	at := time.Now()
	var snapshots smartSnapshotSync
	var pending smartReceipt
	out := make(chan *agentv1.AgentMessage, 1)
	send := func(seq int64, status string) {
		t.Helper()
		sample := diskhealth.Snapshot{CollectionSequence: seq, Status: status}
		upload, ok := snapshots.prepare(t.Context(), sample, at, true)
		if !ok {
			t.Fatalf("suppressed upload %d", seq)
		}
		pending.send(out, seq, upload)
		if len(out) == 0 || (<-out).GetSequence() != seq {
			t.Fatalf("missing upload %d", seq)
		}
	}
	send(1, "ok")
	send(2, "ok") // Lost ACK.
	pending.confirm(smartStored(1))
	mismatch := smartStored(2)
	mismatch.Sequence = 1
	pending.confirm(mismatch)
	send(3, "ok")
	rejected := smartStored(3)
	rejected.GetAck().Accepted = false
	pending.confirm(rejected)
	pending.confirm(smartStored(3)) // A conflicting duplicate must not win.
	send(4, "ok")
	ignored := smartStored(4)
	ignored.GetAck().SmartStored = false
	pending.confirm(ignored)
	send(5, "ok")
	pending.confirm(smartStored(5))
	send(6, "unavailable")
	send(7, "ok") // A -> B -> A while B is still pending.
	pending.confirm(smartStored(6))
	send(8, "ok")
	pending.confirm(smartStored(8))
	pending.confirm(smartStored(6))
	if _, ok := snapshots.prepare(t.Context(), diskhealth.Snapshot{Status: "ok"}, at, true); ok {
		t.Fatal("late ACK lost the current baseline")
	}
}

func TestSmartSnapshotLeaseAndQueue(t *testing.T) {
	at := time.Now()
	var snapshots smartSnapshotSync
	var pending smartReceipt
	out := make(chan *agentv1.AgentMessage, 1)
	sample := diskhealth.Snapshot{PolicyRevision: 2, Status: "ok"}
	allowed, stop := context.WithCancel(t.Context())
	defer stop()
	first, _ := snapshots.prepare(allowed, sample, at, true)
	pending.send(out, 1, first)
	<-out
	pending.confirm(smartStored(1))
	stop()
	if _, ok := snapshots.prepare(allowed, sample, at, true); ok {
		t.Fatal("an expired lease produced an upload")
	}
	pending.send(out, 2, first)
	if len(out) != 0 {
		t.Fatal("queued result outlived its lease")
	}
	resumed, ok := snapshots.prepare(t.Context(), sample, at, true)
	if !ok {
		t.Fatal("same revision recovery reused the expired lease's confirmation")
	}
	out <- &agentv1.AgentMessage{}
	pending.send(out, 3, resumed)
	<-out
	pending.confirm(smartStored(3))
	if _, ok := snapshots.prepare(t.Context(), sample, at, true); !ok {
		t.Fatal("a full queue suppressed the next poll")
	}
	for seq := int64(4); seq <= 5; seq++ {
		legacy, ok := snapshots.prepare(t.Context(), sample, at, false)
		if !ok || legacy.stored != nil {
			t.Fatal("legacy session tracked snapshot confirmations")
		}
		pending.send(out, seq, legacy)
		<-out
		pending.confirm(smartStored(seq))
	}
}
