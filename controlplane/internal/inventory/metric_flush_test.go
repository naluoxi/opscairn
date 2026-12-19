package inventory

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type blockedMetricConnector struct {
	attempts atomic.Int32
}

func (*blockedMetricConnector) Driver() driver.Driver { return nil }

func (c *blockedMetricConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.attempts.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// Two waves of disconnected Agents. Each transaction holds a worker until
// its SQL deadline, so the retention boundary can move between waves.
func blockedMetricStore(t *testing.T, at time.Time) (*Store, *blockedMetricConnector) {
	t.Helper()
	c := &blockedMetricConnector{}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	ids, err := idgen.New(1)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, ids)
	s.metrics.agents = make(map[string]*metricStream)
	for host := idgen.ID(1); host <= 8; host++ {
		agent := fmt.Sprint(host)
		st := &metricStream{host: host, refs: 1}
		st.bytes = st.baseline.size()
		s.metrics.agents[agent] = st
		s.metrics.bytes += st.bytes
		if err := s.AcceptMetric(agent, host, Metric{}, at); err != nil {
			t.Fatal(err)
		}
		s.ReleaseMetrics(agent)
	}
	return s, c
}

func TestMetricExpiryDuringBlockedFlush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := time.Now().Truncate(time.Minute).Add(time.Minute)
		s, c := blockedMetricStore(t, before.Add(-metricRetention+time.Second))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.RunMetrics(ctx)
		}()
		synctest.Wait()
		time.Sleep(time.Until(before.Add(2 * time.Second)))
		synctest.Wait()
		if pending := len(s.PendingSamples(nil, time.Time{}, before)); pending != 4 {
			t.Fatalf("expected only the four in-flight samples, got %d", pending)
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		cancel()
		<-done
		if c.attempts.Load() != 4 || len(s.metrics.agents) != 0 || s.metrics.bytes != 0 {
			t.Fatalf("attempts=%d agents=%d bytes=%d", c.attempts.Load(), len(s.metrics.agents), s.metrics.bytes)
		}
	})
}

func TestMetricExpiryAtDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := time.Now().Truncate(time.Minute)
		s, c := blockedMetricStore(t, before.Add(-metricRetention))
		if err := s.flushMetrics(t.Context(), before, time.Time{}); err == nil {
			t.Fatal("blocked SQL succeeded")
		}
		if c.attempts.Load() != 4 || len(s.metrics.agents) != 0 || s.metrics.bytes != 0 {
			t.Fatalf("attempts=%d agents=%d bytes=%d", c.attempts.Load(), len(s.metrics.agents), s.metrics.bytes)
		}
	})
}

func TestMetricExplicitFlushKeepsFixedCutoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := time.Now().Truncate(time.Minute)
		s, c := blockedMetricStore(t, before.Add(-metricRetention))
		if err := s.FlushMetrics(t.Context(), before); err == nil {
			t.Fatal("blocked SQL succeeded")
		}
		if pending := len(s.PendingSamples(nil, time.Time{}, before)); c.attempts.Load() != 8 || pending != 8 {
			t.Fatalf("attempts=%d pending=%d", c.attempts.Load(), pending)
		}
		if err := s.FlushMetrics(t.Context(), before.Add(time.Microsecond)); err != nil {
			t.Fatal(err)
		}
		if len(s.metrics.agents) != 0 || s.metrics.bytes != 0 {
			t.Fatalf("agents=%d bytes=%d", len(s.metrics.agents), s.metrics.bytes)
		}
	})
}
