package inventory

import (
	"context"
	"database/sql"
	"fmt"
	"math/big"
	"sort"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const dashboardBucketWidth = 15 * time.Minute

type DashboardTraffic struct {
	Start   time.Time              `json:"start"`
	End     time.Time              `json:"end"`
	Points  []HistoryPoint         `json:"points"`
	Ranking []DashboardTrafficRank `json:"ranking"`
}

type DashboardTrafficRank struct {
	HostID   idgen.ID `json:"host_id"`
	Sent     string   `json:"sent"`
	Received string   `json:"received"`
}

type dashboardHostPart struct {
	bucket, intervalStart        time.Time
	sendRateSum, recvRateSum     float64
	sendRateCount, recvRateCount int64
	observed, samples            int64
	sent, received               big.Int
}

type dashboardHostWindow struct {
	end   time.Time
	parts []dashboardHostPart
}

type dashboardTrafficCache struct {
	mu    sync.Mutex
	hosts map[idgen.ID]dashboardHostWindow
}

// DashboardTraffic reads closed buckets so that cached buckets never include a
// changing live tail. The cache stores independent per-host facts and callers
// must supply the currently authorized host IDs on every read.
func (s *Store) DashboardTraffic(ctx context.Context, visible []idgen.ID, now time.Time) (DashboardTraffic, error) {
	end := now.UTC().Truncate(dashboardBucketWidth)
	start := end.Add(-24 * time.Hour)
	result := DashboardTraffic{Start: start, End: end, Points: []HistoryPoint{}, Ranking: []DashboardTrafficRank{}}
	if len(visible) == 0 {
		return result, nil
	}

	s.dashboard.mu.Lock()
	defer s.dashboard.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if s.dashboard.hosts == nil {
		s.dashboard.hosts = make(map[idgen.ID]dashboardHostWindow)
	}
	for host, window := range s.dashboard.hosts {
		if !window.end.After(start) || window.end.After(end) {
			delete(s.dashboard.hosts, host)
		}
	}
	ids, from := make([]int64, 0, len(visible)), make([]time.Time, 0, len(visible))
	for _, host := range visible {
		last := s.dashboard.hosts[host].end
		if last.Equal(end) {
			continue
		}
		ids = append(ids, int64(host))
		if last.Before(start) {
			last = start
		}
		from = append(from, last)
	}
	if len(ids) != 0 {
		tail, err := readDashboardHostTraffic(ctx, s.db, ids, from, end)
		if err != nil {
			return result, err
		}
		for _, id := range ids {
			host := idgen.ID(id)
			parts := s.dashboard.hosts[host].parts
			first := sort.Search(len(parts), func(i int) bool { return !parts[i].bucket.Before(start) })
			s.dashboard.hosts[host] = dashboardHostWindow{end: end, parts: append(parts[first:], tail[host]...)}
		}
	}

	trend := make(map[time.Time]*dashboardBucket, 96)
	type rankedHost struct {
		DashboardTrafficRank
		total big.Int
	}
	ranked := make([]rankedHost, 0, len(visible))
	for _, host := range visible {
		buckets, totals := dashboardHostBuckets(s.dashboard.hosts[host].parts, start)
		if !totals.intervalStart.IsZero() {
			rank := DashboardTrafficRank{HostID: host, Sent: totals.sent.String(), Received: totals.received.String()}
			ranked = append(ranked, rankedHost{rank, *new(big.Int).Add(&totals.sent, &totals.received)})
		}
		for at, bucket := range buckets {
			combined := trend[at]
			if combined == nil {
				combined = &dashboardBucket{}
				trend[at] = combined
			}
			if bucket.sendRateCount > 0 {
				combined.sendRateSum += bucket.sendRateSum / float64(bucket.sendRateCount)
				combined.sendRateCount++
			}
			if bucket.recvRateCount > 0 {
				combined.recvRateSum += bucket.recvRateSum / float64(bucket.recvRateCount)
				combined.recvRateCount++
			}
			combined.samples += bucket.samples
			combined.addBytes(&bucket.dashboardHostPart, start)
		}
	}
	for at := start; at.Before(end); at = at.Add(dashboardBucketWidth) {
		bucket := trend[at]
		if bucket == nil {
			continue
		}
		if at.Equal(start) && !bucket.intervalStart.IsZero() {
			seed := &dashboardBucket{dashboardHostPart: dashboardHostPart{intervalStart: start}}
			result.Points = append(result.Points, seed.point(start))
		}
		result.Points = append(result.Points, bucket.point(at.Add(dashboardBucketWidth)))
	}
	sort.Slice(ranked, func(i, j int) bool {
		if cmp := ranked[i].total.Cmp(&ranked[j].total); cmp != 0 {
			return cmp > 0
		}
		return ranked[i].HostID < ranked[j].HostID
	})
	for _, item := range ranked[:min(len(ranked), 5)] {
		result.Ranking = append(result.Ranking, item.DashboardTrafficRank)
	}
	return result, nil
}

type dashboardBucket struct {
	dashboardHostPart
}

func (b *dashboardBucket) addBytes(part *dashboardHostPart, start time.Time) {
	if part.intervalStart.Before(start) {
		return
	}
	if b.intervalStart.IsZero() || part.intervalStart.Before(b.intervalStart) {
		b.intervalStart = part.intervalStart
	}
	b.sent.Add(&b.sent, &part.sent)
	b.received.Add(&b.received, &part.received)
	b.observed += part.observed
}

func dashboardHostBuckets(parts []dashboardHostPart, start time.Time) (map[time.Time]*dashboardBucket, dashboardBucket) {
	buckets := make(map[time.Time]*dashboardBucket)
	var totals dashboardBucket
	for i := range parts {
		part := &parts[i]
		bucket := buckets[part.bucket]
		if bucket == nil {
			bucket = &dashboardBucket{}
			buckets[part.bucket] = bucket
		}
		bucket.sendRateSum += part.sendRateSum
		bucket.recvRateSum += part.recvRateSum
		bucket.sendRateCount += part.sendRateCount
		bucket.recvRateCount += part.recvRateCount
		bucket.samples += part.samples
		bucket.addBytes(part, start)
		totals.addBytes(part, start)
	}
	return buckets, totals
}

func (b *dashboardBucket) point(at time.Time) HistoryPoint {
	point := HistoryPoint{At: at, Resolution: int(dashboardBucketWidth / time.Second), Values: map[string]float64{}}
	if b.sendRateCount > 0 {
		point.Values["net_uplink_send"] = b.sendRateSum
	}
	if b.recvRateCount > 0 {
		point.Values["net_uplink_recv"] = b.recvRateSum
	}
	if !b.intervalStart.IsZero() {
		point.NetworkBytes = &NetworkBytes{
			Sent: b.sent.String(), Received: b.received.String(),
			IntervalStart: b.intervalStart, Complete: b.observed == b.samples,
		}
	}
	return point
}

func readDashboardHostTraffic(ctx context.Context, db historyReader, ids []int64, from []time.Time, end time.Time) (map[idgen.ID][]dashboardHostPart, error) {
	rows, err := db.QueryContext(ctx, dashboardTrafficSQL, ids, from, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[idgen.ID][]dashboardHostPart)
	for rows.Next() {
		var host idgen.ID
		var part dashboardHostPart
		var at sql.NullTime
		var sent, received sql.NullString
		if err := rows.Scan(&host, &part.bucket, &part.sendRateSum, &part.recvRateSum, &part.sendRateCount, &part.recvRateCount,
			&sent, &received, &at, &part.observed, &part.samples); err != nil {
			return nil, err
		}
		part.bucket = part.bucket.UTC()
		if at.Valid && sent.Valid && received.Valid {
			if _, ok := part.sent.SetString(sent.String, 10); !ok {
				return nil, fmt.Errorf("invalid dashboard upload bytes")
			}
			if _, ok := part.received.SetString(received.String, 10); !ok {
				return nil, fmt.Errorf("invalid dashboard download bytes")
			}
			part.intervalStart = at.Time
		}
		result[host] = append(result[host], part)
	}
	return result, rows.Err()
}

// Group byte intervals by their starting quarter-hour as well as their end
// bucket. When the 24-hour window advances, only the intervals crossing the
// new boundary are excluded, even when they share a bucket with newer bytes.
const dashboardTrafficSQL = `
WITH requested AS (
  SELECT * FROM unnest($1::bigint[], $2::timestamptz[]) AS r(host_id, from_at)
), source AS (
  SELECT r.host_id, m.sampled_at AS at,
         m.net_uplink_send AS send_sum, m.net_uplink_recv AS recv_sum,
         (m.net_uplink_send IS NOT NULL)::int AS send_count,
         (m.net_uplink_recv IS NOT NULL)::int AS recv_count,
         m.net_sent_bytes AS sent, m.net_received_bytes AS received, m.net_interval_start AS interval_start,
         CASE WHEN m.net_sent_bytes IS NOT NULL AND m.net_uplink_send IS NOT NULL AND m.net_uplink_recv IS NOT NULL
                   AND m.sampled_at - m.net_interval_start <= interval '6 seconds' THEN 1 ELSE 0 END::bigint AS observed,
         1 AS samples
  FROM requested r JOIN agents a ON a.host_id=r.host_id
  JOIN agent_metric_samples m ON m.agent_id=a.id AND m.sampled_at>=r.from_at AND m.sampled_at<$3
  UNION ALL
  SELECT r.host_id, m.bucket_at, m.net_uplink_send_sum, m.net_uplink_recv_sum,
         coalesce(m.net_uplink_send_count,0), coalesce(m.net_uplink_recv_count,0),
         m.net_sent_bytes, m.net_received_bytes, m.net_interval_start,
         coalesce(m.net_observation_count,0), coalesce(m.cpu_count,0)
  FROM requested r JOIN agents a ON a.host_id=r.host_id
  JOIN agent_metric_rollups m ON m.agent_id=a.id AND m.bucket_at>=r.from_at AND m.bucket_at<$3
       AND m.bucket_at + m.resolution * interval '1 second'<=$3
)
SELECT host_id, date_bin(interval '15 minutes',at,'1970-01-01'::timestamptz) AS bucket,
       coalesce(sum(send_sum),0), coalesce(sum(recv_sum),0), sum(send_count), sum(recv_count),
       sum(sent)::text, sum(received)::text, min(interval_start), sum(observed)::bigint, sum(samples)
FROM source
GROUP BY host_id,bucket,date_bin(interval '15 minutes',interval_start,'1970-01-01'::timestamptz)
ORDER BY host_id,bucket`

func (s *Store) PanelDatabaseBytes(ctx context.Context) (idgen.Long, error) {
	var size idgen.Long
	err := s.db.QueryRowContext(ctx, "SELECT pg_database_size(current_database())").Scan(&size)
	return size, err
}
