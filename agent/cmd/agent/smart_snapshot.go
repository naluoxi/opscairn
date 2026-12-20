package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync/atomic"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

type smartUpload struct {
	allowed context.Context
	data    []byte
	stored  *atomic.Bool
}

// Owned by the collector for one Connect. Only the most recent upload can
// suppress a poll, and only after the Panel has committed that exact upload.
type smartSnapshotSync struct {
	allowed context.Context
	at      time.Time
	digest  [sha256.Size]byte
	stored  *atomic.Bool
}

func (s *smartSnapshotSync) prepare(allowed context.Context, snapshot diskhealth.Snapshot, at time.Time, negotiated bool) (smartUpload, bool) {
	if allowed.Err() != nil {
		return smartUpload{}, false
	}
	upload := smartUpload{allowed: allowed}
	if negotiated {
		// Poll can mutate maps and timestamps returned on previous calls.
		// Freeze the wire content, excluding only the two per-poll fields.
		stable := snapshot
		stable.CollectionSequence = 0
		stable.SampledAt = time.Time{}
		data, err := json.Marshal(stable)
		if err != nil || len(data) > diskhealth.MaxBytes {
			return smartUpload{}, false
		}
		digest := sha256.Sum256(data)
		if s.stored != nil && s.stored.Load() && s.allowed.Err() == nil && at.Sub(s.at) < time.Minute && s.digest == digest {
			return smartUpload{}, false
		}
		// Invalidate the old baseline before handing off. An unconfirmed
		// A -> B -> A transition must still send the second A.
		upload.stored = new(atomic.Bool)
		*s = smartSnapshotSync{allowed: allowed, at: at, digest: digest, stored: upload.stored}
	}
	data, err := json.Marshal(snapshot)
	if err != nil || len(data) > diskhealth.MaxBytes || allowed.Err() != nil {
		return smartUpload{}, false
	}
	upload.data = data
	return upload, true
}

// Only the Connect loop reads and writes the pending receipt. A new poll
// never waits for an outstanding or lost acknowledgement.
type smartReceipt struct {
	sequence int64
	stored   *atomic.Bool
}

func (r *smartReceipt) send(out chan<- *agentv1.AgentMessage, seq int64, upload smartUpload) {
	if upload.allowed.Err() != nil {
		return
	}
	message := &agentv1.AgentMessage{Sequence: seq, Payload: &agentv1.AgentMessage_SmartSnapshotJson{SmartSnapshotJson: upload.data}}
	select {
	case out <- message:
		*r = smartReceipt{sequence: seq, stored: upload.stored}
	default:
		// Backpressure leaves this result unconfirmed. Retry next poll.
	}
}

func (r *smartReceipt) confirm(msg *agentv1.ControlMessage) {
	ack := msg.GetAck()
	if r.stored == nil || msg.GetSequence() != r.sequence || ack.GetSequence() != r.sequence {
		return
	}
	r.stored.Store(ack.GetAccepted() && ack.GetSmartStored())
	*r = smartReceipt{}
}
