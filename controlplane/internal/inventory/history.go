package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"math"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const MaxHistory = 720 * time.Hour

type HistoryPoint struct {
	At           time.Time          `json:"at"`
	Resolution   int                `json:"resolution"`
	Values       map[string]float64 `json:"values"`
	Minimum      map[string]float64 `json:"minimum"`
	Maximum      map[string]float64 `json:"maximum"`
	Samples      map[string]int     `json:"samples"`
	BucketStart  time.Time          `json:"bucket_start,omitzero"`
	BucketEnd    time.Time          `json:"bucket_end,omitzero"`
	NetworkBytes *NetworkBytes      `json:"network_bytes,omitempty"`
}

// A bucket can contain measured bytes and still have an unobserved interval.
// Decimal strings retain exact counter differences and sums on the wire.
type NetworkBytes struct {
	Sent          string    `json:"sent"`
	Received      string    `json:"received"`
	Complete      bool      `json:"complete"`
	IntervalStart time.Time `json:"interval_start"`
}

type aggregate struct {
	Sum   float64 `json:"sum"`
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
}

// History uses a bounded number of UTC-aligned buckets. A missing bucket is
// omitted, never synthesized as a zero. Callers must authorize the host first.
func (s *Store) History(ctx context.Context, host idgen.ID, start, end time.Time) ([]HistoryPoint, error) {
	return s.queryHistory(ctx, s.db, host, "", start, end, false)
}

// EventHistory excludes other Agent identities and rollups crossing the exact
// requested window. Callers must authorize the event's host before reading.
func (s *Store) EventHistory(ctx context.Context, host idgen.ID, agent string, start, end time.Time) ([]HistoryPoint, error) {
	if agent == "" {
		return nil, ErrInvalid
	}
	return s.queryHistory(ctx, s.db, host, agent, start, end, false)
}

type historyReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func pendingJSON(samples []PendingSample) ([]byte, error) {
	if len(samples) == 0 {
		// jsonb_array_elements needs an array, not JSON null.
		return []byte("[]"), nil
	}
	return json.Marshal(samples)
}

func (s *Store) queryHistory(ctx context.Context, db historyReader, host idgen.ID, agent string, start, end time.Time, public bool) ([]HistoryPoint, error) {
	if !end.After(start) || end.Sub(start) > MaxHistory || start.Before(time.Now().Add(-MaxHistory-time.Minute)) || end.After(time.Now().Add(time.Minute)) {
		return nil, ErrInvalid
	}
	if oldest := time.Now().Add(-MaxHistory); start.Before(oldest) {
		start = oldest
	}
	targetBuckets := 600
	if public {
		// A partial UTC-aligned bucket at either end can span one extra row.
		targetBuckets = 599
	}
	seconds := int(math.Ceil(end.Sub(start).Seconds() / float64(targetBuckets)))
	if seconds < 3 {
		seconds = 3
	}
	if end.Sub(start) > 7*24*time.Hour {
		if seconds < 300 {
			seconds = 300
		}
	} else if start.Before(time.Now().Add(-24*time.Hour)) && seconds < 60 {
		seconds = 60
	}
	query := privateHistorySQL
	if public {
		query = publicHistorySQL
	}
	pending, err := pendingJSON(s.PendingSamples([]idgen.ID{host}, start, end))
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, host, start, end, seconds, agent, pending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistoryPoint{}
	for rows.Next() {
		var at, bucketStart, bucketEnd time.Time
		var data []byte
		var sent, received sql.NullString
		var intervalStart sql.NullTime
		var complete bool
		if err := rows.Scan(&at, &bucketStart, &bucketEnd, &data, &sent, &received, &intervalStart, &complete); err != nil {
			return nil, err
		}
		stats := map[string]aggregate{}
		if err := json.Unmarshal(data, &stats); err != nil {
			return nil, err
		}
		point := HistoryPoint{At: at, Resolution: seconds, Values: map[string]float64{}, Minimum: map[string]float64{}, Maximum: map[string]float64{}, Samples: map[string]int{}}
		// Keep At as the shared UTC bin key. Network totals belong at the
		// closing edge of the contributing raw or indivisible archive buckets.
		point.BucketStart, point.BucketEnd = bucketStart, bucketEnd
		if sent.Valid && received.Valid && intervalStart.Valid {
			point.NetworkBytes = &NetworkBytes{Sent: sent.String, Received: received.String, Complete: complete, IntervalStart: intervalStart.Time}
		}
		for key, stat := range stats {
			if stat.Count > 0 {
				point.Values[key] = stat.Sum / float64(stat.Count)
				point.Minimum[key] = stat.Min
				point.Maximum[key] = stat.Max
				point.Samples[key] = stat.Count
			}
		}
		// A display bucket spans several samples. A missing mount sample
		// creates a gap even if another sample in that bucket had a disk.
		if public && point.Samples["disk"] != point.Samples["cpu"] {
			delete(point.Values, "disk")
		}
		out = append(out, point)
	}
	return out, rows.Err()
}

// RetainHistory moves raw data into disjoint tiers in one transaction. Advisory
// locking prevents overlapping workers; transaction failure keeps source rows.
func (s *Store) RetainHistory(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(140017059)").Scan(&locked); err != nil || !locked {
		return err
	}
	// Cutoffs align to five minutes, keeping tiers non-overlapping.
	recent := now.Add(-24 * time.Hour).UTC().Truncate(5 * time.Minute)
	week := now.Add(-7 * 24 * time.Hour).UTC().Truncate(5 * time.Minute)
	oldest := now.Add(-MaxHistory)
	if _, err := tx.ExecContext(ctx, archiveSamples, recent, oldest); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, archiveMinutes, week, oldest); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_metric_rollups WHERE bucket_at < $1", oldest); err != nil {
		return err
	}
	if err := retainSmartHistory(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RunRetention(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		work, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := s.RetainHistory(work, time.Now())
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("[monitoring] history maintenance failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
