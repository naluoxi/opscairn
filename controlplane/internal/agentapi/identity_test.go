package agentapi

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func newIdentityTestHub(t *testing.T) *Hub {
	h := NewHub()
	t.Cleanup(func() {
		// Let the ticker observe that the last registration is gone.
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if h.rechecking {
			t.Error("empty Hub kept its ticker")
		}
	})
	return h
}

func registerTestIdentity(t *testing.T, h *Hub, id string, check lookupBindings) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	c := &agentConn{agentID: id, cancel: cancel}
	h.RegisterConn(c)
	t.Cleanup(func() { h.unregisterGeneration(id, c) })
	if check != nil {
		h.watchIdentity(c, 42, check)
	}
	return ctx
}

func TestIdentityBatchBoundaries(t *testing.T) {
	for _, n := range []int{31, 32, 33, 64, 256} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newIdentityTestHub(t)
				checked := make(chan []string, n)
				lookup := func(_ context.Context, ids []string) (map[string]int64, error) {
					checked <- ids
					result := make(map[string]int64)
					for _, id := range ids {
						result[id] = 42
					}
					return result, nil
				}
				for i := range n {
					registerTestIdentity(t, h, fmt.Sprint(i), lookup)
				}
				registerTestIdentity(t, h, "registration_pending", nil)
				synctest.Wait()
				for range 2 {
					time.Sleep(2 * time.Second)
					synctest.Wait()
					if len(checked) != (n+31)/32 {
						t.Fatalf("unexpected batch count %d", len(checked))
					}
					seen := make(map[string]bool)
					for len(checked) > 0 {
						batch := <-checked
						if len(batch) > 32 {
							t.Fatalf("oversized batch %d", len(batch))
						}
						for _, id := range batch {
							if seen[id] || id == "registration_pending" {
								t.Fatalf("unexpected identity %q", id)
							}
							seen[id] = true
						}
					}
					if len(seen) != n {
						t.Fatalf("checked %d connections, want %d", len(seen), n)
					}
				}
			})
		})
	}
}

func TestIdentityChecksKeepReplacements(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newIdentityTestHub(t)
		release := make(chan struct{})
		lookup := func(ctx context.Context, _ []string) (map[string]int64, error) {
			<-release
			if ctx.Err() != nil {
				t.Error("one departure cancelled the query")
			}
			return map[string]int64{"active": 42, "rebound": 43}, nil
		}
		active := registerTestIdentity(t, h, "active", lookup)
		rebound := registerTestIdentity(t, h, "rebound", lookup)
		revoked := registerTestIdentity(t, h, "revoked", lookup)
		registerTestIdentity(t, h, "leaving", lookup)
		registerTestIdentity(t, h, "replaced", lookup)
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		h.DisconnectAgent("leaving")
		fresh := registerTestIdentity(t, h, "replaced", lookup)
		close(release)
		synctest.Wait()
		if active.Err() != nil || fresh.Err() != nil || rebound.Err() == nil || revoked.Err() == nil {
			t.Fatal("wrong generation or binding cancelled")
		}
	})
}

func TestIdentityPartialResultsFailOnlyTheirBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newIdentityTestHub(t)
		var survivor string
		lookup := func(_ context.Context, ids []string) (map[string]int64, error) {
			first := map[string]int64{ids[0]: 42}
			if len(ids) == 1 {
				survivor = ids[0]
				return first, nil
			}
			return first, errors.New("interrupted after first row")
		}
		members := make(map[string]context.Context)
		for i := range 33 {
			id := fmt.Sprint(i)
			members[id] = registerTestIdentity(t, h, id, lookup)
		}
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if survivor == "" {
			t.Fatal("missing independent successful batch")
		}
		for id, ctx := range members {
			if (ctx.Err() == nil) != (id == survivor) {
				t.Fatalf("unexpected connection state for %s", id)
			}
		}
	})
}

func TestIdentitySlowQueryCatchesUpWithoutOverlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newIdentityTestHub(t)
		start := time.Now()
		var calls atomic.Int32
		active := registerTestIdentity(t, h, "a", func(ctx context.Context, _ []string) (map[string]int64, error) {
			switch calls.Add(1) {
			case 1:
				time.Sleep(2500 * time.Millisecond)
			case 2:
				deadline, _ := ctx.Deadline()
				if time.Since(start) != 4500*time.Millisecond || deadline.Sub(start) != 7*time.Second {
					t.Error("catch-up did not use the missed tick")
				}
			}
			return map[string]int64{"a": 42}, nil
		})
		synctest.Wait()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if calls.Load() != 2 || active.Err() != nil {
			t.Fatal("missed immediate follow-up or cancelled a valid connection")
		}
	})
}

func TestIdentityDeadlineIncludesWaitingBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newIdentityTestHub(t)
		release := make(chan struct{})
		defer close(release)
		var calls atomic.Int32
		started := make(chan string, 2)
		lookup := func(_ context.Context, ids []string) (map[string]int64, error) {
			calls.Add(1)
			started <- ids[0]
			<-release // Simulate a driver that has not yet returned after timeout.
			return nil, errors.New("database unavailable")
		}
		var members []context.Context
		for i := range 65 {
			members = append(members, registerTestIdentity(t, h, fmt.Sprint(i), lookup))
		}
		synctest.Wait()
		time.Sleep(5*time.Second - time.Millisecond)
		synctest.Wait()
		for _, ctx := range members {
			if ctx.Err() != nil {
				t.Fatal("premature cancellation")
			}
		}
		// Replace one member of an in-flight batch just before the deadline.
		fresh := registerTestIdentity(t, h, <-started, lookup)
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("concurrent queries %d, want 2", calls.Load())
		}
		for _, ctx := range members {
			if ctx.Err() == nil {
				t.Fatal("timed-out connection survived")
			}
		}
		if fresh.Err() != nil {
			t.Fatal("late timeout cancelled a replacement")
		}
	})
}
