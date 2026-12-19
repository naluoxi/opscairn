package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// FlushMetrics seals minutes strictly before the cutoff. Readers continue
// to see sealed samples during SQL, rollback, and commit reconciliation.
func (s *Store) FlushMetrics(ctx context.Context, before time.Time) error {
	return s.flushMetrics(ctx, before, before.Add(-metricRetention))
}

// Explicit flushes use the caller's timeline. Live flushes and shutdown
// pass a zero cutoff so queued workers age data at dispatch, not at wakeup.
func metricExpiry(cutoff time.Time) time.Time {
	if !cutoff.IsZero() {
		return cutoff
	}
	return time.Now().Truncate(time.Microsecond).Add(-metricRetention)
}

func (s *Store) flushMetrics(ctx context.Context, before, expire time.Time) error {
	buf := &s.metrics
	buf.flush.Lock()
	defer buf.flush.Unlock()
	buf.mu.Lock()
	var agents []string
	for agent, st := range buf.agents {
		if len(st.queue) > 0 && st.queue[0].minute.Before(before) {
			agents = append(agents, agent)
		}
	}
	buf.mu.Unlock()
	var workers sync.WaitGroup
	var mu sync.Mutex
	var result error
	jobs := make(chan string, len(agents))
	for _, agent := range agents {
		jobs <- agent
	}
	close(jobs)
	for range min(4, len(agents)) {
		workers.Go(func() {
			for agent := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := s.flushAgent(ctx, agent, before, expire); err != nil {
					mu.Lock()
					result = errors.Join(result, fmt.Errorf("agent %s: %w", agent, err))
					mu.Unlock()
				}
			}
		})
	}
	workers.Wait()
	return errors.Join(result, ctx.Err())
}

func (s *Store) flushAgent(ctx context.Context, agent string, before, expire time.Time) error {
	buf := &s.metrics
	buf.mu.Lock()
	defer buf.mu.Unlock()
	st := buf.agents[agent]
	if st == nil {
		return nil
	}
	for len(st.queue) > 0 {
		s.expireStream(agent, st, metricExpiry(expire))
		if len(st.queue) == 0 || !st.queue[0].minute.Before(before) {
			break
		}
		b := st.queue[0]
		// Receipt time belongs to the Panel. Keep the closed boundary across
		// disconnects even after the last stream for an Agent is released.
		if end := b.minute.Add(time.Minute); end.After(buf.sealedThrough) {
			buf.sealedThrough = end
		}
		st.writing = true
		buf.mu.Unlock()

		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.commitBatch(writeCtx, agent, st.host, b)
		cancel()
		buf.mu.Lock()
		if buf.agents[agent] != st {
			return nil
		}
		st.writing = false
		if len(st.queue) == 0 || st.queue[0] != b {
			// A reconnect loaded a more recent durable checkpoint.
			buf.releaseIdle(agent, st)
			return nil
		}
		if errors.Is(err, errSuperseded) {
			s.dropMinute(agent, st, "superseded")
			continue
		}
		if errors.Is(err, sql.ErrNoRows) {
			buf.mu.Unlock()
			s.RetireMetrics(agent)
			buf.mu.Lock()
			return nil
		}
		if err != nil {
			s.expireStream(agent, st, metricExpiry(expire))
			buf.releaseIdle(agent, st)
			return err
		}
		s.dropMinute(agent, st, "")
	}
	buf.releaseIdle(agent, st)
	return nil
}

// The caller owns metrics.mu and must never trim an in-flight transaction.
func (s *Store) expireStream(agent string, st *metricStream, cutoff time.Time) {
	for len(st.queue) != 0 {
		b := st.queue[0]
		if !b.seen.Before(cutoff) {
			s.expirePoints(agent, st, b, cutoff)
			return
		}
		s.dropMinute(agent, st, "age")
	}
}

// SQL may be blocked for multiple waves of workers or in retry backoff.
// Keep aging the other queues without polling SQL or adding work to readers.
func (s *Store) runMetricExpiry(ctx context.Context) {
	buf := &s.metrics
	for ctx.Err() == nil {
		buf.mu.Lock()
		cutoff := metricExpiry(time.Time{})
		next := cutoff.Add(metricRetention)
		for agent, st := range buf.agents {
			if !st.writing {
				s.expireStream(agent, st, cutoff)
			}
			if len(st.queue) == 0 {
				buf.releaseIdle(agent, st)
				continue
			}
			b := st.queue[0]
			first := b.seen
			if len(b.rows) > 0 {
				first = b.rows[0].SampledAt
			}
			if first.Before(next) {
				next = first
			}
		}
		buf.mu.Unlock()
		// Coalesce staggered expirations during outages. SQL dispatch always
		// enforces the exact cutoff, including the point on the boundary.
		wait := max(time.Second, time.Until(next.Add(metricRetention+time.Microsecond)))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// A retry can fall inside the oldest minute. Preserve the valid suffix and
// its original interval deltas instead of dropping a whole minute too early.
func (s *Store) expirePoints(agent string, st *metricStream, b *metricBatch, expire time.Time) {
	n := 0
	for n < len(b.rows) && b.rows[n].SampledAt.Before(expire) {
		n++
	}
	if n == 0 {
		return
	}
	log.Printf("[metrics] evicted agent=%s from=%s through=%s rows=%d reason=age", agent, b.rows[0].SampledAt, b.rows[n-1].SampledAt, n)
	s.dashboard.sampleAccepted(st.host, b.minute)
	original := b.size()
	b.rows = append([]PendingSample(nil), b.rows[n:]...)
	if len(b.rows) == 0 {
		b.latest = nil
	}
	st.points -= n
	st.bytes -= original - b.size()
	s.metrics.bytes -= original - b.size()
}

// Normal operation wakes only at minute boundaries. Bound failure retries
// without delaying ingestion or sharing an Agent stream's lifetime.
func (s *Store) RunMetrics(ctx context.Context) {
	var expiry sync.WaitGroup
	expiry.Go(func() { s.runMetricExpiry(ctx) })
	defer expiry.Wait()
	retry := time.Duration(0)
	for {
		now := time.Now()
		next := now.Truncate(time.Minute).Add(time.Minute)
		wait := next.Sub(now)
		if retry > 0 {
			wait = min(wait, retry)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		now = time.Now()
		before := now.Truncate(time.Minute)
		if err := s.flushMetrics(ctx, before, time.Time{}); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[metrics] minute flush failed: %v", err)
			retry = min(15*time.Second, max(time.Second, 2*retry))
		} else if !time.Now().Before(before.Add(time.Minute)) {
			// A slow flush crossed another boundary.
			retry = time.Millisecond
		} else {
			retry = 0
		}
	}
}

// DrainMetrics rejects subsequent admissions and includes the last short
// minute. The database and active Panel session must outlive this call.
func (s *Store) DrainMetrics(ctx context.Context) error {
	buf := &s.metrics
	buf.mu.Lock()
	buf.closed = true
	buf.mu.Unlock()
	for {
		err := s.flushMetrics(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), time.Time{})
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			buf.mu.Lock()
			defer buf.mu.Unlock()
			rows, minutes := 0, 0
			for _, st := range buf.agents {
				rows += st.points
				minutes += len(st.queue)
			}
			return fmt.Errorf("unflushed metric batches=%d rows=%d: %w", minutes, rows, err)
		case <-time.After(time.Second):
		}
	}
}
