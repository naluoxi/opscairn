package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/smartcollector"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func TestSmartLeaseExpiresFromRequestAndRejectsReplays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		output := make(chan *agentv1.AgentMessage, 16)
		s := &smartSession{parent: ctx, output: output, leases: make(chan *agentv1.SmartLease)}
		defer s.close()
		go s.runLeases()

		first := (<-output).GetSmartLeaseRequest()
		time.Sleep(diskhealth.LeaseInterval)
		second := (<-output).GetSmartLeaseRequest()
		sent := time.Now()
		time.Sleep(time.Second)
		grant := &agentv1.SmartLease{RequestId: second.GetRequestId(), Revision: 2, Enabled: true, TtlMs: 12000}
		s.leases <- grant
		if state := (<-output).GetSmartPolicyState(); !state.GetEnabled() || state.GetRevision() != 2 {
			t.Fatalf("valid lease denied: %v", state)
		}
		allowed, done, ok := s.begin()
		if !ok {
			t.Fatal("valid lease did not allow a reader")
		}
		go func() { <-allowed.Done(); done() }()

		s.leases <- &agentv1.SmartLease{RequestId: first.GetRequestId(), Revision: 9, Enabled: true, TtlMs: 12000}
		s.leases <- grant
		time.Sleep(time.Until(sent.Add(diskhealth.LeaseDuration - time.Millisecond)))
		if allowed.Err() != nil {
			t.Fatal("lease ended early")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if allowed.Err() == nil || s.revision != 2 {
			t.Fatal("out-of-order or repeated reply extended or replaced the lease")
		}
	})
}

func TestSmartLeaseRejectsLateInvalidAndOldGenerationReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		output := make(chan *agentv1.AgentMessage, 16)
		s := &smartSession{parent: ctx, output: output, leases: make(chan *agentv1.SmartLease)}
		defer s.close()
		go s.runLeases()

		id := (<-output).GetSmartLeaseRequest().GetRequestId()
		time.Sleep(diskhealth.LeaseDuration + time.Millisecond)
		s.leases <- &agentv1.SmartLease{RequestId: id, Revision: 1, Enabled: true, TtlMs: 12000}
		synctest.Wait()
		if _, done, ok := s.begin(); ok {
			done()
			t.Fatal("late reply authorized collection")
		}
		cancel()
		s.close()

		reconnectOutput := make(chan *agentv1.AgentMessage, 16)
		reconnectCtx, disconnect := context.WithCancel(t.Context())
		defer disconnect()
		reconnect := &smartSession{parent: reconnectCtx, output: reconnectOutput, leases: make(chan *agentv1.SmartLease)}
		defer reconnect.close()
		go reconnect.runLeases()
		fresh := (<-reconnectOutput).GetSmartLeaseRequest().GetRequestId()
		reconnect.leases <- &agentv1.SmartLease{RequestId: id, Revision: 1, Enabled: true, TtlMs: 12000}
		reconnect.leases <- &agentv1.SmartLease{RequestId: fresh, Revision: 1, Enabled: true, TtlMs: 12001}
		synctest.Wait()
		if _, done, ok := reconnect.begin(); ok {
			done()
			t.Fatal("reconnect accepted an old request or excessive TTL")
		}
	})
}

func TestSmartLeaseDisableCannotBeUndoneAtAnOldRevision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &smartSession{parent: t.Context(), output: make(chan *agentv1.AgentMessage, 16)}
		defer s.close()
		if !s.applyLease(&agentv1.SmartLease{Revision: 2, Enabled: true, TtlMs: 12000}, time.Now()) {
			t.Fatal("enabled lease rejected")
		}
		allowed, done, ok := s.begin()
		if !ok {
			t.Fatal("reader not admitted")
		}
		drained := make(chan bool, 1)
		go func() { drained <- s.applyLease(&agentv1.SmartLease{Revision: 3}, time.Now()) }()
		<-allowed.Done()
		synctest.Wait()
		if len(drained) != 0 {
			t.Error("disable was acknowledged before the reader drained")
		}
		done()
		if !<-drained {
			t.Fatal("disable rejected")
		}
		for _, revision := range []int64{2, 3} {
			if s.applyLease(&agentv1.SmartLease{Revision: revision, Enabled: true, TtlMs: 12000}, time.Now()) {
				t.Fatalf("revision %d restored a disabled lease", revision)
			}
		}
		if !s.applyLease(&agentv1.SmartLease{Revision: 4, Enabled: true, TtlMs: 12000}, time.Now()) {
			t.Fatal("newly enabled revision rejected")
		}
	})
}

func TestSmartLeaseStateChangesAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		output := make(chan *agentv1.AgentMessage, 1)
		s := &smartSession{parent: t.Context(), output: output}
		defer s.close()
		renew := func(revision int64, enabled bool) {
			t.Helper()
			lease := &agentv1.SmartLease{Revision: revision, Enabled: enabled}
			if enabled {
				lease.TtlMs = 12000
			}
			if !s.applyLease(lease, time.Now()) {
				t.Fatal("lease rejected")
			}
		}
		check := func(revision int64, enabled bool) {
			t.Helper()
			select {
			case msg := <-output:
				state := msg.GetSmartPolicyState()
				if state.GetRevision() != revision || state.GetEnabled() != enabled {
					t.Fatalf("unexpected state %v", state)
				}
			default:
				t.Fatal("missing state")
			}
		}
		renew(1, false)
		check(1, false)
		renew(1, false)
		if len(output) != 0 {
			t.Fatal("duplicate disabled state")
		}
		renew(2, false)
		renew(3, true) // No room for this report.
		check(2, false)
		renew(3, true)
		check(3, true)
		time.Sleep(9 * time.Second)
		renew(3, true)
		time.Sleep(4 * time.Second)
		if len(output) != 0 {
			t.Fatal("renewal repeated a report or failed to extend the deadline")
		}
		time.Sleep(8 * time.Second)
		synctest.Wait()
		check(3, false)
		renew(3, true)
		check(3, true)
		output <- &agentv1.AgentMessage{}
		time.Sleep(diskhealth.LeaseDuration)
		synctest.Wait()
		<-output // Expiry report could not be queued.
		renew(3, true)
		check(3, true)
		renew(4, true)
		check(4, true)
	})
}

func TestSmartLeaseRetriesExpiryWithoutRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		output := make(chan *agentv1.AgentMessage, 2)
		s := &smartSession{parent: ctx, output: output, leases: make(chan *agentv1.SmartLease)}
		defer s.close()
		go s.runLeases()
		request := (<-output).GetSmartLeaseRequest()
		s.leases <- &agentv1.SmartLease{RequestId: request.RequestId, Revision: 2, Enabled: true, TtlMs: 1000}
		<-output
		output <- &agentv1.AgentMessage{}
		output <- &agentv1.AgentMessage{}
		time.Sleep(time.Second)
		synctest.Wait()
		<-output
		<-output
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(output) != 2 || (<-output).GetSmartLeaseRequest() == nil {
			t.Fatal("expected a lease request and a retried stop confirmation")
		}
		if state := (<-output).GetSmartPolicyState(); state.GetRevision() != 2 || state.GetEnabled() {
			t.Fatalf("incorrect stop confirmation: %v", state)
		}
	})
}

func TestSmartLegacyPolicyRepeatsConfirmation(t *testing.T) {
	output := make(chan *agentv1.AgentMessage, 2)
	s := &smartSession{parent: t.Context(), output: output}
	defer s.close()
	for i := int64(1); i <= 2; i++ {
		s.apply(&agentv1.SmartPolicy{Revision: 1, IssuedAtUnixMs: i})
	}
	if len(output) != 2 {
		t.Fatal("legacy policy refresh lost its confirmation")
	}
}

func TestSmartPolicyStartsDeniedAndDrainsOnDisable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	output := make(chan *agentv1.AgentMessage, 16)
	session := &smartSession{parent: ctx, output: output}
	defer session.close()
	if _, _, ok := session.begin(); ok {
		t.Fatal("new session authorized before policy")
	}
	now := time.Now()
	session.apply(&agentv1.SmartPolicy{Enabled: true, Revision: 2, IssuedAtUnixMs: now.UnixMilli(), ExpiresAtUnixMs: now.Add(time.Second).UnixMilli()})
	allowed, done, ok := session.begin()
	if !ok {
		t.Fatal("valid policy denied")
	}
	disabled := make(chan struct{})
	go func() {
		session.apply(&agentv1.SmartPolicy{Revision: 3, IssuedAtUnixMs: now.Add(time.Millisecond).UnixMilli()})
		close(disabled)
	}()
	select {
	case <-allowed.Done():
	case <-time.After(5 * time.Second):
		done()
		t.Fatal("disable did not cancel the active reader")
	}
	select {
	case <-disabled:
		done()
		t.Fatal("disable acknowledged before reader drained")
	default:
	}
	done()
	select {
	case <-disabled:
	case <-time.After(5 * time.Second):
		t.Fatal("disable did not finish after reader drained")
	}
	if _, _, ok := session.begin(); ok {
		t.Fatal("disabled policy allowed read")
	}
	session.apply(&agentv1.SmartPolicy{Enabled: true, Revision: 2, IssuedAtUnixMs: now.Add(2 * time.Millisecond).UnixMilli(), ExpiresAtUnixMs: now.Add(time.Second).UnixMilli()})
	if _, _, ok := session.begin(); ok {
		t.Fatal("stale config re-enabled collection")
	}
	reconnect := &smartSession{parent: ctx, output: output}
	if _, _, ok := reconnect.begin(); ok {
		t.Fatal("reconnect inherited authorization")
	}
}

func TestSmartPolicyExpiryCancelsReaders(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &smartSession{parent: ctx, output: make(chan *agentv1.AgentMessage, 8)}
	defer s.close()
	now := time.Now()
	s.apply(&agentv1.SmartPolicy{Enabled: true, Revision: 1, IssuedAtUnixMs: now.UnixMilli(), ExpiresAtUnixMs: now.Add(60 * time.Millisecond).UnixMilli()})
	allowed, done, ok := s.begin()
	if !ok {
		t.Fatal("lease rejected")
	}
	select {
	case <-allowed.Done():
		done()
	case <-time.After(time.Second):
		done()
		t.Fatal("lease did not cancel reader")
	}
}

func TestSmartDisabledInvokesNoCollectorOrRaw(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux collection runtime")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "smartctl"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	var calls atomic.Int32
	previous := smartCollector
	smartCollector = &smartcollector.Collector{Run: func(context.Context, string, ...string) ([]byte, int, bool) { calls.Add(1); return nil, 0, false }}
	defer func() { smartCollector = previous }()
	ctx, cancel := context.WithCancel(context.Background())
	s := &smartSession{parent: ctx, output: make(chan *agentv1.AgentMessage, 8)}
	output := make(chan smartUpload, 1)
	finished := make(chan struct{})
	go func() { collectSmart(ctx, make(chan struct{}), output, s, true); close(finished) }()
	runSmart(ctx, nil, &agentv1.FileOpen{SessionId: "denied", Token: "denied"}, s)
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-finished
	s.close()
	if calls.Load() != 0 || len(output) != 0 {
		t.Fatal("disabled session performed collection")
	}
}

func TestSmartPolicyUpdatesRemainBounded(t *testing.T) {
	s := &smartSession{updates: make(chan *agentv1.SmartPolicy, 1)}
	for i := int64(1); i <= 100; i++ {
		s.submit(&agentv1.SmartPolicy{Revision: i})
	}
	if len(s.updates) != 1 || (<-s.updates).Revision != 100 {
		t.Fatal("policy queue retained stale updates")
	}
}
