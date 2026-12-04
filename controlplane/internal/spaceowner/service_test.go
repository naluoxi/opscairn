package spaceowner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type testBackend struct {
	mu          sync.Mutex
	capacity    int64
	created     []Lease
	removed     []Lease
	failRemoval bool
}

func (b *testBackend) EnsureSpace(_ context.Context, key string, capacity int64) (Space, error) {
	b.mu.Lock()
	b.capacity = capacity
	b.mu.Unlock()
	return b.Stats(context.Background(), key)
}

func (b *testBackend) Stats(_ context.Context, key string) (Space, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Space{UserKey: key, CapacityBytes: b.capacity, AvailableBytes: b.capacity, FilesystemAvailableBytes: b.capacity}, nil
}

func (b *testBackend) CreateLease(_ context.Context, lease Lease) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.created = append(b.created, lease)
	return nil
}

func (b *testBackend) RemoveLease(_ context.Context, lease Lease) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failRemoval {
		return ErrUnavailable
	}
	b.removed = append(b.removed, lease)
	return nil
}

func fixture(t *testing.T) (*Service, *testBackend) {
	t.Helper()
	backend := &testBackend{capacity: 100}
	service, err := NewService(backend, "127.0.0.1:1445")
	if err != nil {
		t.Fatal(err)
	}
	return service, backend
}

func TestLeaseIdentityAndIdempotentAcquire(t *testing.T) {
	service, backend := fixture(t)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	first, err := service.Acquire(ctx, "alice", "device", expires)
	if err != nil {
		t.Fatal(err)
	}
	again, err := service.Acquire(ctx, "alice", "device", expires.Add(time.Minute))
	if err != nil || first.Password != again.Password || len(backend.created) != 1 {
		t.Fatalf("duplicate acquire changed credentials or recreated account: %v", err)
	}
	other, err := service.Acquire(ctx, "bob", "device", expires)
	if err != nil || first.Username == other.Username || first.Share == other.Share || first.Password == other.Password {
		t.Fatalf("different users did not receive isolated credentials: %v", err)
	}
	if strings.Contains(first.String(), first.Password) {
		t.Fatal("credential exposed through formatting")
	}
	if _, err := service.Acquire(ctx, "../alice", "device", expires); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid user key accepted")
	}
	if _, err := service.Acquire(ctx, "alice", "late", time.Now().Add(25*time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Fatal("unbounded lease accepted")
	}
}

func TestRevocationClosesOnlyItsFlowsAndCannotBeRenewedAfterFailure(t *testing.T) {
	service, backend := fixture(t)
	ctx := context.Background()
	for _, key := range []string{"first", "second"} {
		if _, err := service.Acquire(ctx, "alice", key, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	a, peerA := net.Pipe()
	b, peerB := net.Pipe()
	defer peerA.Close()
	defer peerB.Close()
	defer b.Close()
	if _, err := service.trackFlow("alice", "first", a); err != nil {
		t.Fatal(err)
	}
	if _, err := service.trackFlow("alice", "second", b); err != nil {
		t.Fatal(err)
	}
	backend.failRemoval = true
	if err := service.Release(ctx, "alice", "first"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("revocation failure hidden: %v", err)
	}
	if _, err := peerA.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("revoked flow stayed open: %v", err)
	}
	if _, err := service.Renew(ctx, "alice", "first", time.Now().Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatal("partly revoked lease could be renewed")
	}
	go b.Write([]byte("x"))
	if _, err := io.ReadFull(peerB, make([]byte, 1)); err != nil {
		t.Fatalf("unrelated device flow closed: %v", err)
	}
	backend.failRemoval = false
	if err := service.Release(ctx, "alice", "first"); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentWebReservationsShareOneAllowance(t *testing.T) {
	service, _ := fixture(t)
	var workers sync.WaitGroup
	ready := make(chan struct{})
	releases := make(chan func(), 20)
	for range 20 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-ready
			_, release, err := service.reserveUpload(context.Background(), "alice", 10)
			if err == nil {
				releases <- release
			} else if !errors.Is(err, ErrNoSpace) {
				t.Errorf("unexpected reservation error: %v", err)
			}
		}()
	}
	close(ready)
	workers.Wait()
	close(releases)
	if len(releases) != 10 {
		t.Fatalf("accepted %d concurrent reservations, want 10", len(releases))
	}
	if _, release, err := service.reserveUpload(context.Background(), "bob", 100); err != nil {
		t.Fatal("another user's allowance was blocked")
	} else {
		release()
	}
	for release := range releases {
		release()
		release() // Cleanup is idempotent and cannot make reservations negative.
	}
	if budget, release, err := service.reserveUpload(context.Background(), "alice", -1); err != nil || budget != 100 {
		t.Fatalf("unknown length did not reserve all remaining allowance: %d %v", budget, err)
	} else {
		release()
	}
}

func TestUploadReceiveBoundaries(t *testing.T) {
	for _, test := range []struct {
		name, body string
		size, cap  int64
		want       error
		written    string
	}{
		{"known", "ab", 2, 2, nil, "ab"},
		{"empty", "", 0, 0, nil, ""},
		{"short", "a", 2, 2, ErrInvalid, "a"},
		{"extra", "abc", 2, 2, ErrInvalid, "ab"},
		{"unknown", "ab", -1, 5, nil, "ab"},
		{"unknown exceeds", "abc", -1, 2, ErrNoSpace, "ab"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			_, err := receiveUpload(&output, strings.NewReader(test.body), test.size, test.cap)
			if !errors.Is(err, test.want) || output.String() != test.written {
				t.Fatalf("receive = %q/%v, want %q/%v", output.String(), err, test.written, test.want)
			}
		})
	}
}

func TestLocalServiceCapacityAndLeaseContract(t *testing.T) {
	service, _ := fixture(t)
	ctx := context.Background()
	space, err := service.EnsureSpace(ctx, "alice", MinCapacity)
	if err != nil || space.CapacityBytes != MinCapacity || space.QuotaEnforced {
		t.Fatalf("capacity contract: %+v %v", space, err)
	}
	lease, err := service.Acquire(ctx, "alice", "device", time.Now().Add(time.Hour))
	if err != nil || lease.Password == "" {
		t.Fatal("internal credential handoff failed")
	}
	if err := service.Release(ctx, "alice", "device"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Renew(ctx, "alice", "device", time.Now().Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatal("released lease renewed")
	}
	if _, err := service.EnsureSpace(ctx, "alice", MinCapacity-1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("undersized capacity accepted: %v", err)
	}
	if _, err := service.EnsureSpace(ctx, "../alice", MinCapacity); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid user key accepted: %v", err)
	}
}

func TestDialLeaseTracksRevocation(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upstream.Close() })
	go func() {
		for {
			conn, err := upstream.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	service, err := NewService(&testBackend{capacity: 100}, upstream.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connections := make([]net.Conn, 2)
	for index, id := range []string{"first", "second"} {
		if _, err := service.Acquire(ctx, "alice", id, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		conn, err := service.DialLease(ctx, "alice", id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		connections[index] = conn
	}
	if err := service.Release(ctx, "alice", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := connections[0].Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("revoked SMB stream remained open: %v", err)
	}
	if _, err := connections[1].Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	response := make([]byte, 2)
	if _, err := io.ReadFull(connections[1], response); err != nil || string(response) != "ok" {
		t.Fatalf("another device's SMB stream failed: %q %v", response, err)
	}
	if _, err := service.DialLease(ctx, "alice", "first"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked lease reconnected: %v", err)
	}

	flowCtx, cancelFlow := context.WithCancel(ctx)
	defer cancelFlow()
	flow, err := service.DialLease(flowCtx, "alice", "second")
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Close()
	if err := flow.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	cancelFlow()
	if _, err := flow.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("canceled SMB stream stayed open: %v", err)
	}
}

func TestLocalLeaseExpiryClosesFlowAndRemovesShare(t *testing.T) {
	service, backend := fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	expires := time.Now().Add(time.Minute)
	if _, err := service.Acquire(ctx, "alice", "device", expires); err != nil {
		t.Fatal(err)
	}
	flow, peer := net.Pipe()
	defer flow.Close()
	defer peer.Close()
	if _, err := service.trackFlow("alice", "device", flow); err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return expires }
	go service.RunExpiry(ctx)
	if err := peer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("expired SMB stream stayed open: %v", err)
	}
	if _, err := service.Renew(ctx, "alice", "device", expires.Add(time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired lease renewed: %v", err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.removed) != 1 || backend.removed[0].LeaseID != "device" {
		t.Fatal("expiry did not remove the lease’s share")
	}
}
