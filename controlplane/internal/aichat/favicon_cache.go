package aichat

import (
	"container/list"
	"context"
	"sync"
	"time"
)

const (
	faviconBytes       = 4 * 1024 * 1024
	faviconDomains     = 512
	faviconParallelism = 8
	faviconMaxResponse = 32 * 1024
	faviconFresh       = 24 * time.Hour
	faviconStale       = 7 * 24 * time.Hour
	faviconFailure     = 5 * time.Minute
	faviconRequestWait = 900 * time.Millisecond
	faviconFetchLimit  = 4 * time.Second
)

type faviconEntry struct {
	host    string
	data    []byte
	saved   time.Time
	retryAt time.Time
}

type faviconFlight struct {
	done chan struct{}
	data []byte
}

type faviconCache struct {
	mu      sync.Mutex
	ctx     context.Context
	fetch   func(context.Context, string) []byte
	now     func() time.Time
	entries map[string]*list.Element
	lru     list.List
	bytes   int
	flights map[string]*faviconFlight
}

func newFaviconCache(ctx context.Context, fetch func(context.Context, string) []byte) *faviconCache {
	return &faviconCache{ctx: ctx, fetch: fetch, now: time.Now, entries: make(map[string]*list.Element), flights: make(map[string]*faviconFlight)}
}

func (c *faviconCache) get(ctx context.Context, host string) []byte {
	if ctx.Err() != nil || c.ctx.Err() != nil {
		return nil
	}
	c.mu.Lock()
	now := c.now()
	var stale []byte
	if element := c.entries[host]; element != nil {
		c.lru.MoveToFront(element)
		entry := element.Value.(*faviconEntry)
		if now.Sub(entry.saved) < faviconStale {
			stale = entry.data
		}
		if len(stale) != 0 && now.Sub(entry.saved) < faviconFresh || now.Before(entry.retryAt) {
			c.mu.Unlock()
			return stale
		}
	}
	flight := c.flights[host]
	if flight == nil && len(c.flights) < faviconParallelism {
		flight = &faviconFlight{done: make(chan struct{})}
		c.flights[host] = flight
		go c.refresh(host, flight)
	}
	c.mu.Unlock()
	if len(stale) != 0 || flight == nil {
		return stale
	}
	wait := time.NewTimer(faviconRequestWait)
	defer wait.Stop()
	select {
	case <-flight.done:
		return flight.data
	case <-ctx.Done():
	case <-wait.C:
	}
	return nil
}

func (c *faviconCache) refresh(host string, flight *faviconFlight) {
	ctx, cancel := context.WithTimeout(c.ctx, faviconFetchLimit)
	data := c.fetch(ctx, host)
	cancel()

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entry := faviconEntry{host: host}
	if element := c.entries[host]; element != nil {
		previous := element.Value.(*faviconEntry)
		if now.Sub(previous.saved) < faviconStale {
			entry.data, entry.saved = previous.data, previous.saved
		}
		c.remove(element)
	}
	if len(data) == 0 || len(data) > faviconMaxResponse {
		entry.retryAt = now.Add(faviconFailure)
	} else {
		entry.data, entry.saved = data, now
	}
	c.entries[host] = c.lru.PushFront(&entry)
	c.bytes += len(entry.data)
	for c.bytes > faviconBytes || c.lru.Len() > faviconDomains {
		c.remove(c.lru.Back())
	}
	flight.data = entry.data
	delete(c.flights, host)
	close(flight.done)
}

func (c *faviconCache) remove(element *list.Element) {
	entry := element.Value.(*faviconEntry)
	delete(c.entries, entry.host)
	c.bytes -= len(entry.data)
	c.lru.Remove(element)
}
