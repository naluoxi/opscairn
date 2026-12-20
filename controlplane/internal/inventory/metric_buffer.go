package inventory

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const (
	metricRetention  = 5 * time.Minute
	maxPendingPoints = 256 // 100 normally, with room for jitter and reconnects
	maxAgentBytes    = 8 << 20
	maxPendingBytes  = 128 << 20
	maxMetricAgents  = 16384
)

var errMetricCapacity = errors.New("metric buffer capacity exceeded")

// WithPanelSession is installed once, before accepting any Agent stream.
func (s *Store) WithPanelSession(session func() context.Context) { s.metrics.session = session }

func (s *Store) MetricSession() context.Context {
	if s.metrics.session == nil {
		return context.Background()
	}
	return s.metrics.session()
}

type metricBuffer struct {
	session       func() context.Context
	mu            sync.Mutex
	agents        map[string]*metricStream
	bytes         int
	closed        bool
	flush         sync.Mutex
	sealedThrough time.Time
}

// Owned by Panel, across connection replacements. Only the newest point of
// each minute needs the complete details payload and counter checkpoint.
type metricStream struct {
	host     idgen.ID
	refs     int
	loading  chan struct{}
	session  context.Context
	baseline metricCheckpoint
	queue    []*metricBatch
	bytes    int
	points   int
	writing  bool
}

type recentMetric struct {
	host   idgen.ID
	seen   time.Time
	latest *metricSnapshot
}

// Reserve the identity before loading its checkpoint. Concurrent reconnects
// must not reinstall an old SQL result after a faster connection has flushed.
func (s *Store) PrepareMetrics(ctx context.Context, agent string, host idgen.ID) error {
	buf := &s.metrics
	buf.mu.Lock()
	defer buf.mu.Unlock()
	var st *metricStream
	for {
		if buf.closed || ctx.Err() != nil {
			return context.Canceled
		}
		st = buf.agents[agent]
		if st == nil {
			if len(buf.agents) >= maxMetricAgents {
				return errMetricCapacity
			}
			if buf.agents == nil {
				buf.agents = make(map[string]*metricStream)
			}
			st = &metricStream{host: host}
			buf.agents[agent] = st
			break
		}
		if st.host != host {
			return sql.ErrNoRows
		}
		if ready := st.loading; ready != nil {
			buf.mu.Unlock()
			select {
			case <-ready:
			case <-ctx.Done():
			}
			buf.mu.Lock()
			continue
		}
		if st.session == nil || st.session.Err() != nil {
			break
		}
		st.refs++
		return nil
	}
	session := s.MetricSession()
	st.loading = make(chan struct{})
	buf.mu.Unlock()
	base, err := readBaseline(ctx, s.db, agent, host)
	buf.mu.Lock()
	close(st.loading)
	st.loading = nil
	if buf.agents[agent] != st {
		return sql.ErrNoRows
	}
	if buf.closed || session == nil || session.Err() != nil {
		err = context.Canceled
	}
	if err == nil && (st.session == nil || base.at.After(st.baseline.at)) {
		// If a different Panel served this Agent during a database outage,
		// its later counter baseline supersedes our disconnected generation.
		size := base.size()
		if size > maxAgentBytes || buf.bytes-st.bytes+size > maxPendingBytes {
			err = errMetricCapacity
		} else {
			for len(st.queue) > 0 {
				s.dropMinute(agent, st, "superseded")
			}
			buf.bytes += size - st.bytes
			st.baseline, st.bytes = base, size
		}
	}
	if err != nil {
		buf.releaseIdle(agent, st)
		return err
	}
	st.session = session
	st.refs++
	return nil
}

func (buf *metricBuffer) releaseIdle(agent string, st *metricStream) {
	if st.refs == 0 && st.loading == nil && len(st.queue) == 0 && !st.writing {
		buf.bytes -= st.bytes
		delete(buf.agents, agent)
	}
}

func (s *Store) ReleaseMetrics(agent string) {
	buf := &s.metrics
	buf.mu.Lock()
	defer buf.mu.Unlock()
	if st := buf.agents[agent]; st != nil {
		st.refs--
		buf.releaseIdle(agent, st)
	}
}

// RetireMetrics is called only after permanent retirement commits.
func (s *Store) RetireMetrics(agent string) {
	buf := &s.metrics
	buf.mu.Lock()
	defer buf.mu.Unlock()
	if st := buf.agents[agent]; st != nil {
		for _, b := range st.queue {
			s.dashboard.sampleAccepted(st.host, b.minute)
		}
		buf.bytes -= st.bytes
		delete(buf.agents, agent)
	}
}

func (s *Store) recentMetrics() map[string]recentMetric {
	buf := &s.metrics
	buf.mu.Lock()
	defer buf.mu.Unlock()
	out := make(map[string]recentMetric, len(buf.agents))
	for agent, st := range buf.agents {
		if len(st.queue) == 0 {
			continue
		}
		v := recentMetric{host: st.host, seen: st.queue[len(st.queue)-1].seen}
		for i := len(st.queue) - 1; i >= 0; i-- {
			if st.queue[i].latest != nil {
				v.latest = st.queue[i].latest
				break
			}
		}
		out[agent] = v
	}
	return out
}

// Take this snapshot before opening the SQL read snapshot. Committed rows
// may overlap and must be deduplicated by ID before aggregating.
func (s *Store) PendingSamples(hosts []idgen.ID, start, end time.Time) []PendingSample {
	visible := make(map[idgen.ID]bool, len(hosts))
	for _, id := range hosts {
		visible[id] = true
	}
	buf := &s.metrics
	buf.mu.Lock()
	defer buf.mu.Unlock()
	var out []PendingSample
	for _, st := range buf.agents {
		if hosts != nil && !visible[st.host] {
			continue
		}
		for _, b := range st.queue {
			if b.seen.Before(start) || !b.minute.Before(end) {
				continue
			}
			for _, row := range b.rows {
				if !row.SampledAt.Before(start) && row.SampledAt.Before(end) {
					out = append(out, row)
				}
			}
		}
	}
	return out
}

func (s *Store) AcceptMetric(agent string, host idgen.ID, m Metric, at time.Time) error {
	return s.AcceptMetricContext(context.Background(), agent, host, m, at)
}

func (s *Store) AcceptMetricContext(ctx context.Context, agent string, host idgen.ID, m Metric, at time.Time) error {
	at = at.UTC().Truncate(time.Microsecond)
	row, snapshot, err := prepareSample(agent, host, m, at)
	if err != nil {
		return err
	}
	if err = s.enqueueMetric(ctx, agent, host, &at, m, &row, snapshot); err != nil {
		return err
	}
	s.dashboard.sampleAccepted(host, at)
	s.observeAccepted(agent, at, snapshot, m)
	return nil
}

func (s *Store) AcceptHeartbeat(ctx context.Context, agent string, host idgen.ID, at time.Time) error {
	at = at.UTC().Truncate(time.Microsecond)
	if err := s.enqueueMetric(ctx, agent, host, &at, Metric{}, nil, nil); err != nil {
		return err
	}
	s.observeAccepted(agent, at, nil, Metric{})
	return nil
}

func (s *Store) enqueueMetric(ctx context.Context, agent string, host idgen.ID, receipt *time.Time, m Metric, row *PendingSample, snapshot *metricSnapshot) error {
	buf := &s.metrics
	buf.mu.Lock()
	defer buf.mu.Unlock()
	st := buf.agents[agent]
	if buf.closed || (buf.session != nil && buf.session() == nil) || ctx.Err() != nil || st == nil || st.host != host || st.refs == 0 {
		return context.Canceled
	}
	// For live traffic stamp the validated sample inside the same critical
	// section as minute selection. A slow decode cannot reopen a sealed minute.
	if receipt.IsZero() {
		*receipt = time.Now().UTC().Truncate(time.Microsecond)
		if row != nil {
			row.SampledAt = *receipt
			snapshot.SampledAt = *receipt
		}
	}
	at := *receipt
	if at.Before(st.baseline.at) || at.Before(buf.sealedThrough) {
		return errors.New("Panel clock behind last accepted metric")
	}
	minute := at.Truncate(time.Minute)
	var tail *metricBatch
	if n := len(st.queue); n > 0 {
		last := st.queue[n-1]
		if at.Before(last.seen) {
			return errors.New("out-of-order Panel receipt")
		}
		if last.minute.Equal(minute) {
			tail = last
		}
	}
	next := metricBatch{minute: minute}
	previousSize := 0
	if tail != nil {
		next = *tail
		previousSize = tail.size()
	}
	next.seen = at
	if row != nil {
		snapshot.details.buffer = buf
		snapshot.details.agent = agent
		snapshot.advance(st.baseline, row, m)
		row.ID = s.ids.NewID()
		next.rows = append(next.rows, *row)
		next.latest = snapshot
	}
	delta := next.size() - previousSize
	if row != nil {
		delta += snapshot.metricCheckpoint.size() - st.baseline.size()
	}
	if next.size() > maxAgentBytes || len(next.rows) > maxPendingPoints {
		return errMetricCapacity
	}
	// Only a complete, older minute may be displaced by capacity pressure.
	// An in-flight transaction must remain visible until it resolves.
	for st.bytes+delta > maxAgentBytes || buf.bytes+delta > maxPendingBytes || (row != nil && st.points >= maxPendingPoints) || (tail == nil && len(st.queue) >= 6) {
		if len(st.queue) == 0 || st.queue[0] == tail || st.writing {
			return errMetricCapacity
		}
		s.dropMinute(agent, st, "capacity")
	}
	if tail == nil {
		st.queue = append(st.queue, &next)
	} else {
		*tail = next
	}
	if row != nil {
		st.points++
		st.baseline = snapshot.metricCheckpoint
	}
	st.bytes += delta
	buf.bytes += delta
	return nil
}

func (s *Store) dropMinute(agent string, st *metricStream, reason string) {
	b := st.queue[0]
	if reason != "" {
		log.Printf("[metrics] evicted agent=%s minute=%s through=%s rows=%d reason=%s", agent, b.minute, b.seen, len(b.rows), reason)
		s.dashboard.sampleAccepted(st.host, b.minute)
	}
	st.points -= len(b.rows)
	st.bytes -= b.size()
	s.metrics.bytes -= b.size()
	st.queue[0] = nil
	st.queue = st.queue[1:]
}
