package agentapi

import (
	"context"
	"slices"
	"time"
)

type connectionIdentity struct {
	host   int64
	busy   bool
	missed time.Time
}

type lookupBindings func(context.Context, []string) (map[string]int64, error)

// Both listeners share the Hub. Start its ticker only once, after the first
// registration has committed. A racing replacement owns a different conn.
func (h *Hub) watchIdentity(c *agentConn, host int64, lookup lookupBindings) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[c.agentID] != c {
		return
	}
	c.identity = &connectionIdentity{host: host}
	if !h.rechecking {
		h.rechecking = true
		go h.recheckIdentities(lookup)
	}
}

func (h *Hub) recheckIdentities(lookup lookupBindings) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for at := range tick.C {
		h.mu.Lock()
		var ready []*agentConn
		active := false
		for _, c := range h.conns {
			id := c.identity
			if id == nil {
				continue
			}
			active = true
			if id.busy {
				if id.missed.IsZero() {
					id.missed = at
				}
				continue
			}
			id.busy = true
			ready = append(ready, c)
		}
		h.rechecking = active
		h.mu.Unlock()
		if !active {
			return
		}
		for batch := range slices.Chunk(ready, 32) {
			go h.recheckBatch(at, batch, lookup)
		}
	}
}

func (h *Hub) recheckBatch(at time.Time, batch []*agentConn, lookup lookupBindings) {
	for len(batch) > 0 {
		hosts := h.readBindings(at, batch, lookup)
		h.mu.Lock()
		retry := batch[:0]
		for _, c := range batch {
			if h.conns[c.agentID] != c {
				continue
			}
			id := c.identity
			if host, ok := hosts[c.agentID]; !ok || host != id.host {
				c.identity = nil
				c.cancel()
			} else if !id.missed.IsZero() {
				// All members of this batch missed the same tick.
				at, id.missed = id.missed, time.Time{}
				retry = append(retry, c)
			} else {
				id.busy = false
			}
		}
		h.mu.Unlock()
		batch = retry
	}
}

func (h *Hub) readBindings(at time.Time, batch []*agentConn, lookup lookupBindings) map[string]int64 {
	// One member disconnecting must not cancel the others. The deadline covers
	// waiting both for a query slot and for the database connection pool.
	ctx, cancel := context.WithDeadline(context.Background(), at.Add(3*time.Second))
	defer cancel()
	select {
	case h.recheckSlots <- struct{}{}:
		defer func() { <-h.recheckSlots }()
	case <-ctx.Done():
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	ids := make([]string, len(batch))
	for i, c := range batch {
		ids[i] = c.agentID
	}
	// Cancel only these generations even if the database driver is late
	// returning from the timed-out query.
	stop := context.AfterFunc(ctx, func() {
		for _, c := range batch {
			c.cancel()
		}
	})
	hosts, err := lookup(ctx, ids)
	if !stop() || err != nil || ctx.Err() != nil {
		return nil
	}
	return hosts
}
