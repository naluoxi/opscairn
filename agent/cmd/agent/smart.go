package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/smartcollector"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

var smartCollector = &smartcollector.Collector{}

// Policy state belongs to a Connect generation. A restart or reconnect starts denied.
type smartRevisionKey struct{}

type smartSession struct {
	updates  chan *agentv1.SmartPolicy
	leases   chan *agentv1.SmartLease
	closed   bool
	mu       sync.Mutex
	parent   context.Context
	ctx      context.Context
	cancel   context.CancelFunc
	timer    *time.Timer
	deadline time.Time
	readers  sync.WaitGroup
	revision int64
	issued   int64
	disabled bool
	output   chan<- *agentv1.AgentMessage

	reportedRevision int64
	reportedEnabled  bool
}

func init() {
	if smartcollector.Supported() {
		agentCapabilities = append(agentCapabilities, diskhealth.Capability, diskhealth.PolicyCapability,
			diskhealth.LeaseCapability, diskhealth.ObservationSequenceCapability, diskhealth.SnapshotSyncCapability)
	}
}

// A slow device may delay draining, but must not create unbounded policy workers.
func (s *smartSession) runLegacy() {
	for {
		select {
		case <-s.parent.Done():
			return
		case policy := <-s.updates:
			s.apply(policy)
		}
	}
}

func (s *smartSession) runLeases() {
	tick := time.NewTicker(diskhealth.LeaseInterval)
	defer tick.Stop()
	pending := make(map[string]time.Time)
	request := func() {
		now := time.Now()
		for id, sent := range pending {
			if now.Sub(sent) >= diskhealth.LeaseDuration {
				delete(pending, id)
			}
		}
		id := rand.Text()
		message := &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_SmartLeaseRequest{
			SmartLeaseRequest: &agentv1.SmartLeaseRequest{RequestId: id},
		}}
		// Include local queueing and the round trip in the Agent's lease budget.
		select {
		case s.output <- message:
			pending[id] = now
		default:
		}
	}
	request()
	for {
		select {
		case <-s.parent.Done():
			return
		case <-tick.C:
			request()
			// An expiry report can hit a full queue even when the Panel
			// cannot renew the lease. Retry without waiting for a grant.
			s.mu.Lock()
			if !s.closed && s.revision > 0 && (s.ctx == nil || time.Now().Before(s.deadline)) {
				s.ack(s.ctx != nil)
			}
			s.mu.Unlock()
		case lease := <-s.leases:
			id := lease.GetRequestId()
			sent, ok := pending[id]
			if !ok {
				continue
			}
			delete(pending, id)
			if s.applyLease(lease, sent) {
				for older, started := range pending {
					if !started.After(sent) {
						delete(pending, older)
					}
				}
			}
		}
	}
}

func (s *smartSession) submit(policy *agentv1.SmartPolicy) {
	select {
	case s.updates <- policy:
	default:
		select {
		case <-s.updates:
		default:
		}
		select {
		case s.updates <- policy:
		default:
		}
	}
}

func (s *smartSession) apply(policy *agentv1.SmartPolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || policy.Revision < s.revision || (policy.Revision == s.revision && policy.IssuedAtUnixMs <= s.issued) {
		return
	}
	s.issued = policy.IssuedAtUnixMs
	// Legacy policy pushes still receive a confirmation on each refresh.
	s.reportedRevision = 0
	now := time.Now()
	remaining := time.UnixMilli(policy.ExpiresAtUnixMs).Sub(now)
	enabled := policy.Enabled && policy.Revision > 0 && remaining > 0 && remaining <= diskhealth.LeaseDuration+time.Second
	s.applyLocked(policy.Revision, enabled, now.Add(remaining))
}

func (s *smartSession) applyLease(lease *agentv1.SmartLease, sent time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	revision, enabled := lease.GetRevision(), lease.GetEnabled()
	if s.closed || s.parent.Err() != nil || revision <= 0 || revision < s.revision ||
		(revision == s.revision && s.disabled && enabled) || time.Since(sent) >= diskhealth.LeaseDuration {
		return false
	}
	ttl := time.Duration(lease.GetTtlMs()) * time.Millisecond
	deadline := sent.Add(ttl)
	if enabled {
		if ttl <= 0 || ttl > diskhealth.LeaseDuration || !time.Now().Before(deadline) {
			return false
		}
	} else if ttl != 0 {
		return false
	}
	s.disabled = !enabled
	s.applyLocked(revision, enabled, deadline)
	return true
}

func (s *smartSession) applyLocked(revision int64, enabled bool, deadline time.Time) {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	changed := revision != s.revision
	if enabled && !changed && s.ctx != nil && !time.Now().Before(s.deadline) {
		// Renewal can win the lock just before the expiry callback.
		s.stopLocked()
		s.ack(false)
	}
	if enabled && changed {
		s.stopLocked()
		smartCollector.ResetSamples()
	}
	s.revision = revision
	remaining := time.Until(deadline)
	enabled = enabled && s.parent.Err() == nil && remaining > 0
	if enabled {
		if s.ctx == nil || s.ctx.Err() != nil {
			s.ctx, s.cancel = context.WithCancel(s.parent)
		}
		s.deadline = deadline
		var timer *time.Timer
		timer = time.AfterFunc(remaining, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.timer == timer {
				s.timer = nil
				s.stopLocked()
				s.ack(false)
			}
		})
		s.timer = timer
	} else {
		s.stopLocked()
	}
	s.ack(enabled)
}

func (s *smartSession) ack(enabled bool) {
	if s.revision > 0 && s.reportedRevision == s.revision && s.reportedEnabled == enabled {
		return
	}
	// Status reporting must not hold the reader lock while the stream is backed up.
	select {
	case s.output <- &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_SmartPolicyState{SmartPolicyState: &agentv1.SmartPolicyState{Enabled: enabled, Revision: s.revision}}}:
		s.reportedRevision, s.reportedEnabled = s.revision, enabled
	default:
		// Even if we return to the original state before a retry, report it.
		s.reportedRevision = 0
	}
}

func (s *smartSession) stopLocked() {
	if s.cancel != nil {
		s.cancel()
	}
	s.readers.Wait()
	s.ctx, s.cancel = nil, nil
	s.deadline = time.Time{}
}

func (s *smartSession) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.stopLocked()
}

func (s *smartSession) begin() (context.Context, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil || !time.Now().Before(s.deadline) {
		return nil, nil, false
	}
	s.readers.Add(1)
	return context.WithValue(s.ctx, smartRevisionKey{}, s.revision), s.readers.Done, true
}

const smartPollInterval = 5 * time.Second

// Use the scheduled tick for resync only. Small timer jitter must not defer
// the twelfth poll, and a slow read may have skipped one or more ticks.
func smartPollTime(start, tick time.Time) time.Time {
	return start.Add(tick.Sub(start).Round(smartPollInterval))
}

func collectSmart(ctx context.Context, stop <-chan struct{}, output chan<- smartUpload, session *smartSession, syncSnapshots bool) {
	if !smartcollector.Supported() {
		return
	}
	var snapshots smartSnapshotSync
	start := time.Now()
	at := start
	tick := time.NewTicker(smartPollInterval)
	defer tick.Stop()
	for {
		if allowed, done, ok := session.begin(); ok {
			sample, cancel := context.WithTimeout(allowed, 90*time.Second)
			snapshot := smartCollector.Poll(sample)
			snapshot.PolicyRevision, _ = allowed.Value(smartRevisionKey{}).(int64)
			cancel()
			if upload, ok := snapshots.prepare(allowed, snapshot, at, syncSnapshots); ok {
				select {
				case output <- upload:
				case <-allowed.Done():
				}
			}
			done()
		}
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case tickAt := <-tick.C:
			at = smartPollTime(start, tickAt)
		}
	}
}
func runSmart(ctx context.Context, client agentv1.AgentChannelClient, open *agentv1.FileOpen, session *smartSession) {
	if !smartcollector.Supported() || open.GetSessionId() == "" || open.GetToken() == "" {
		return
	}
	allowed, done, ok := session.begin()
	if !ok {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	stopPolicy := context.AfterFunc(allowed, cancel)
	defer stopPolicy()
	defer cancel()
	stream, err := client.Smart(ctx)
	if err != nil {
		return
	}
	if stream.Send(&agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}) != nil {
		return
	}
	connection := tcpstream.New(ctx, cancel, stream)
	defer connection.Close()
	var request diskhealth.RawRequest
	decoder := json.NewDecoder(io.LimitReader(connection, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil {
		return
	}
	if json.NewEncoder(connection).Encode(smartCollector.Raw(ctx, request.DeviceID)) != nil {
		return
	}
	// Flush the response before the peer closes; immediate cancellation can drop
	// the final gRPC data frame after the local pipe accepted it.
	_ = connection.CloseWrite()
	select {
	case <-connection.Done():
	case <-ctx.Done():
	}
}
