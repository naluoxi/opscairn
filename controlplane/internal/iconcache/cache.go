// Package iconcache bounds image storage and concurrent fetches per service.
package iconcache

import (
	"container/list"
	"context"
	"sync"
	"time"
)

const (
	maxBytes    = 4 * 1024 * 1024
	maxEntries  = 512
	parallelism = 8

	fresh        = 24 * time.Hour
	staleLimit   = 7 * 24 * time.Hour
	failureDelay = 5 * time.Minute

	FetchLimit = 4 * time.Second
)

type cacheEntry struct {
	key     string
	data    []byte
	saved   time.Time
	retryAt time.Time
}

type fetchFlight struct {
	done chan struct{}
	data []byte
}

type Cache struct {
	mu      sync.Mutex
	ctx     context.Context
	maxItem int
	wait    time.Duration
	fetch   func(context.Context, string) []byte
	now     func() time.Time
	entries map[string]*list.Element
	lru     list.List
	bytes   int
	flights map[string]*fetchFlight
}

func New(ctx context.Context, maxItem int, wait time.Duration, fetch func(context.Context, string) []byte) *Cache {
	return &Cache{ctx: ctx, maxItem: maxItem, wait: wait, fetch: fetch, now: time.Now, entries: make(map[string]*list.Element), flights: make(map[string]*fetchFlight)}
}

// Get returns a fresh or stale icon immediately when possible. A cold miss
// waits briefly for a shared fetch, which may outlive the requesting browser.
func (c *Cache) Get(ctx context.Context, key string) []byte {
	if ctx.Err() != nil || c.ctx.Err() != nil {
		return nil
	}
	c.mu.Lock()
	now := c.now()
	var stale []byte
	if element := c.entries[key]; element != nil {
		c.lru.MoveToFront(element)
		entry := element.Value.(*cacheEntry)
		if now.Sub(entry.saved) < staleLimit {
			stale = entry.data
		}
		if len(stale) != 0 && now.Sub(entry.saved) < fresh || now.Before(entry.retryAt) {
			c.mu.Unlock()
			return stale
		}
	}
	flight := c.flights[key]
	if flight == nil && len(c.flights) < parallelism {
		flight = &fetchFlight{done: make(chan struct{})}
		c.flights[key] = flight
		go c.refresh(key, flight)
	}
	c.mu.Unlock()
	if len(stale) != 0 || flight == nil {
		return stale
	}
	wait := time.NewTimer(c.wait)
	defer wait.Stop()
	select {
	case <-flight.done:
		return flight.data
	case <-ctx.Done():
	case <-wait.C:
	}
	return nil
}

func (c *Cache) refresh(key string, flight *fetchFlight) {
	ctx, cancel := context.WithTimeout(c.ctx, FetchLimit)
	data := c.fetch(ctx, key)
	cancel()

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entry := cacheEntry{key: key}
	if element := c.entries[key]; element != nil {
		previous := element.Value.(*cacheEntry)
		if now.Sub(previous.saved) < staleLimit {
			entry.data, entry.saved = previous.data, previous.saved
		}
		c.remove(element)
	}
	if len(data) == 0 || len(data) > c.maxItem {
		entry.retryAt = now.Add(failureDelay)
	} else {
		entry.data, entry.saved = data, now
	}
	c.entries[key] = c.lru.PushFront(&entry)
	c.bytes += len(entry.data)
	for c.bytes > maxBytes || c.lru.Len() > maxEntries {
		c.remove(c.lru.Back())
	}
	flight.data = entry.data
	delete(c.flights, key)
	close(flight.done)
}

func (c *Cache) remove(element *list.Element) {
	entry := element.Value.(*cacheEntry)
	delete(c.entries, entry.key)
	c.bytes -= len(entry.data)
	c.lru.Remove(element)
}
