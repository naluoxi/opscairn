package iconcache

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

const testSize = 32 * 1024

func TestStaleCooldownAndBounds(t *testing.T) {
	now := time.Unix(100000, 0)
	var calls atomic.Int32
	done := make(chan struct{})
	release := make(chan struct{})
	cache := New(context.Background(), testSize, 900*time.Millisecond, func(_ context.Context, _ string) []byte {
		switch calls.Add(1) {
		case 1:
			return []byte("old")
		case 2:
			close(done)
			<-release
			return nil
		}
		return make([]byte, testSize)
	})
	cache.now = func() time.Time { return now }
	ctx := context.Background()
	if string(cache.Get(ctx, "first")) != "old" {
		t.Fatal("cold icon missing")
	}
	cache.mu.Lock()
	now = now.Add(fresh)
	cache.mu.Unlock()
	if string(cache.Get(ctx, "first")) != "old" {
		t.Fatal("stale icon should return without waiting for refresh")
	}
	<-done
	for i := 0; i < 15; i++ {
		if string(cache.Get(ctx, "first")) != "old" || calls.Load() != 2 {
			t.Fatal("stale requests did not coalesce")
		}
	}
	cache.mu.Lock()
	flight := cache.flights["first"]
	cache.mu.Unlock()
	close(release)
	<-flight.done
	if string(cache.Get(ctx, "first")) != "old" || calls.Load() != 2 {
		t.Fatal("failed refresh lost stale image or retried too quickly")
	}
	cache.mu.Lock()
	now = now.Add(staleLimit)
	cache.mu.Unlock()
	if len(cache.Get(ctx, "first")) != testSize || calls.Load() != 3 {
		t.Fatal("expired image and cooldown were not refreshed")
	}
	for i := 0; i < maxBytes/testSize+1; i++ {
		cache.Get(ctx, strconv.Itoa(i))
	}
	if cache.bytes != maxBytes || cache.entries["first"] != nil {
		t.Fatal("cache did not evict by data bound")
	}
	negative := New(ctx, testSize, 900*time.Millisecond, func(context.Context, string) []byte { return nil })
	for i := 0; i <= maxEntries; i++ {
		negative.Get(ctx, strconv.Itoa(i))
	}
	if len(negative.entries) != maxEntries || negative.entries["0"] != nil {
		t.Fatal("negative entries exceeded the domain bound")
	}
}

func TestBoundsConcurrentColdWork(t *testing.T) {
	background, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, parallelism+1)
	release := make(chan struct{})
	var calls atomic.Int32
	cache := New(background, testSize, 900*time.Millisecond, func(ctx context.Context, key string) []byte {
		calls.Add(1)
		started <- struct{}{}
		select {
		case <-release:
			return []byte("icon")
		case <-ctx.Done():
			return nil
		}
	})
	cold := make(chan []byte, parallelism+1)
	for i := 0; i < parallelism; i++ {
		go func(key string) { cold <- cache.Get(background, key) }(strconv.Itoa(i))
	}
	for i := 0; i < parallelism; i++ {
		<-started
	}
	go func() { cold <- cache.Get(background, "0") }()
	if icon := cache.Get(background, "overflow"); icon != nil {
		t.Fatal("saturated cache unexpectedly admitted a ninth upstream fetch")
	}
	if calls.Load() != parallelism {
		t.Fatal("upstream concurrency budget exceeded")
	}
	// Complete the network work only after a cold request has given up.
	select {
	case image := <-cold:
		if image != nil {
			t.Fatal("cold wait should return fallback while fetch is incomplete")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cold request blocked past its wait limit")
	}
	close(release)
	for i := 0; i < parallelism; i++ {
		<-cold
	}
	if calls.Load() != parallelism || string(cache.Get(background, "0")) != "icon" {
		t.Fatal("cold wait discarded completed upstream work or duplicated a flight")
	}
}
