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
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

const MaxHistory = 720 * time.Hour

// Summary excludes static inventory, credentials and per-interface cumulative
// counters. Rates and counters with reset semantics remain distinct.
func metricSummary(details *agentv1.HostDetails) map[string]float64 {
	result := map[string]float64{}
	if details == nil {
		return result
	}
	if details.Swap != nil {
		result["swap"] = details.Swap.UsedPercent
	}
	if details.Load != nil {
		result["load1"] = details.Load.Load1
		result["load5"] = details.Load.Load5
		result["load15"] = details.Load.Load15
	}
	if details.ConnectionCount != nil {
		result["connections"] = float64(*details.ConnectionCount)
	}
	if details.ProcessCount != nil {
		result["processes"] = float64(*details.ProcessCount)
	}
	// Old net_send/net_recv in stored history use a different definition.
	// New samples never infer uplinks from an interface diagnostics list.
	if uplinks := details.NetworkUplinks; uplinks != nil && uplinks.SendRate != nil && uplinks.RecvRate != nil {
		result["net_uplink_send"] = *uplinks.SendRate
		result["net_uplink_recv"] = *uplinks.RecvRate
	}
	return result
}

func encodeDetails(details *agentv1.HostDetails) ([]byte, []byte, error) {
	var body []byte
	var err error
	if details != nil {
		body, err = (protojson.MarshalOptions{UseProtoNames: true}).Marshal(details)
	}
	if err != nil {
		return nil, nil, err
	}
	summary := metricSummary(details)
	for _, v := range summary {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, nil, errors.New("无效扩展指标")
		}
	}
	data, err := json.Marshal(summary)
	return body, data, err
}

type HistoryPoint struct {
	At         time.Time          `json:"at"`
	Resolution int                `json:"resolution"`
	Values     map[string]float64 `json:"values"`
	Minimum    map[string]float64 `json:"minimum"`
	Maximum    map[string]float64 `json:"maximum"`
	Samples    map[string]int     `json:"samples"`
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
	return queryHistory(ctx, s.db, host, "", start, end, false)
}

// EventHistory excludes other Agent identities and rollups crossing the exact
// requested window. Callers must authorize the event's host before reading.
func (s *Store) EventHistory(ctx context.Context, host idgen.ID, agent string, start, end time.Time) ([]HistoryPoint, error) {
	if agent == "" {
		return nil, ErrInvalid
	}
	return queryHistory(ctx, s.db, host, agent, start, end, false)
}

type historyReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryHistory(ctx context.Context, db historyReader, host idgen.ID, agent string, start, end time.Time, public bool) ([]HistoryPoint, error) {
	if !end.After(start) || end.Sub(start) > MaxHistory || start.Before(time.Now().Add(-MaxHistory-time.Minute)) || end.After(time.Now().Add(time.Minute)) {
		return nil, ErrInvalid
	}
	if oldest := time.Now().Add(-MaxHistory); start.Before(oldest) {
		start = oldest
	}
	targetBuckets := 600
	limit := ""
	if public {
		// A partial UTC-aligned bucket at either end can span one extra row.
		targetBuckets = 599
		limit = " LIMIT 600"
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
	// Private metrics retain their original root-disk series. The public series
	// has its own rollup key, absent from archives created before migration 074.
	raw := `jsonb_build_object('cpu',m.cpu_usage,'memory',m.memory_usage,'disk',m.disk_usage) || m.summary`
	rollup := `r.stats - ARRAY['disk_mount','partial_send','partial_recv']`
	seriesKey := `key`
	if public {
		raw = `jsonb_strip_nulls(jsonb_build_object('cpu',m.cpu_usage,'memory',m.memory_usage,
			'disk',monitor_mount_percent(m.details),
			'net_uplink_recv',coalesce(m.summary->'net_uplink_recv',
				CASE WHEN jsonb_typeof(m.details->'network_uplinks'->'recv_rate')='number' THEN m.details->'network_uplinks'->'recv_rate' END),
			'net_uplink_send',coalesce(m.summary->'net_uplink_send',
				CASE WHEN jsonb_typeof(m.details->'network_uplinks'->'send_rate')='number' THEN m.details->'network_uplinks'->'send_rate' END)))`
		rollup = `jsonb_strip_nulls(jsonb_build_object('cpu',r.stats->'cpu','memory',r.stats->'memory',
			'disk',r.stats->'disk_mount','net_uplink_recv',r.stats->'net_uplink_recv',
			'net_uplink_send',r.stats->'net_uplink_send','partial_send',r.stats->'partial_send','partial_recv',r.stats->'partial_recv'))`
		seriesKey = `CASE key WHEN 'partial_send' THEN 'net_uplink_send' WHEN 'partial_recv' THEN 'net_uplink_recv' ELSE key END`
	}
	rows, err := db.QueryContext(ctx, `WITH sources AS (
 SELECT m.sampled_at AS at,(SELECT jsonb_object_agg(key,jsonb_build_object('sum',value,'count',1,'min',value,'max',value))
 FROM jsonb_each(`+raw+`)) AS stats
 FROM agent_metrics m JOIN agents a ON a.id=m.agent_id WHERE a.host_id=$1 AND m.sampled_at >= $2 AND m.sampled_at < $3
 AND ($5='' OR m.agent_id=$5)
 UNION ALL SELECT r.bucket_at,`+rollup+` FROM metric_rollups r JOIN agents a ON a.id=r.agent_id
 WHERE a.host_id=$1 AND r.bucket_at >= $2 AND r.bucket_at < $3
 AND ($5='' OR (r.agent_id=$5 AND r.bucket_at + r.resolution * interval '1 second' <= $3))
), flattened AS (
 SELECT date_bin(($4::integer::text || ' seconds')::interval,at,'1970-01-01'::timestamptz) AS bucket,`+seriesKey+` AS metric,
 sum((value->>'sum')::double precision) AS total,sum((value->>'count')::int) AS n,
 min((value->>'min')::double precision) AS low,max((value->>'max')::double precision) AS high
 FROM sources CROSS JOIN LATERAL jsonb_each(stats) GROUP BY bucket,metric
) SELECT bucket,jsonb_object_agg(metric,jsonb_build_object('sum',total,'count',n,'min',low,'max',high)) FROM flattened GROUP BY bucket ORDER BY bucket`+limit, host, start, end, seconds, agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistoryPoint{}
	for rows.Next() {
		var at time.Time
		var data []byte
		if err := rows.Scan(&at, &data); err != nil {
			return nil, err
		}
		stats := map[string]aggregate{}
		if err := json.Unmarshal(data, &stats); err != nil {
			return nil, err
		}
		point := HistoryPoint{At: at, Resolution: seconds, Values: map[string]float64{}, Minimum: map[string]float64{}, Maximum: map[string]float64{}, Samples: map[string]int{}}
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
	for _, tier := range []struct {
		resolution int
		start, end time.Time
	}{{60, week, recent}, {300, oldest, week}} {
		_, err = tx.ExecContext(ctx, `WITH flattened AS (
 SELECT agent_id,date_bin(($1::integer::text || ' seconds')::interval,sampled_at,'1970-01-01'::timestamptz) AS bucket,key,
 sum(value::text::double precision) AS total,count(*) AS n,min(value::text::double precision) AS low,max(value::text::double precision) AS high
 FROM agent_metrics CROSS JOIN LATERAL jsonb_each(jsonb_build_object('cpu',cpu_usage,'memory',memory_usage,'disk',disk_usage) || summary ||
 jsonb_strip_nulls(jsonb_build_object('disk_mount',monitor_mount_percent(details),
   'partial_send',CASE WHEN NOT summary ? 'net_uplink_send' AND jsonb_typeof(details->'network_uplinks'->'send_rate')='number'
     THEN details->'network_uplinks'->'send_rate' END,
   'partial_recv',CASE WHEN NOT summary ? 'net_uplink_recv' AND jsonb_typeof(details->'network_uplinks'->'recv_rate')='number'
     THEN details->'network_uplinks'->'recv_rate' END)))
 WHERE sampled_at >= $2 AND sampled_at < $3 GROUP BY agent_id,bucket,key
) INSERT INTO metric_rollups(agent_id,bucket_at,resolution,stats)
 SELECT agent_id,bucket,$1::integer,jsonb_object_agg(key,jsonb_build_object('sum',total,'count',n,'min',low,'max',high)) FROM flattened GROUP BY agent_id,bucket
 ON CONFLICT(agent_id,bucket_at,resolution) DO UPDATE SET stats=EXCLUDED.stats`, tier.resolution, tier.start, tier.end)
		if err != nil {
			return err
		}
	}
	// Merge minute summaries into five-minute summaries using weighted counts.
	if _, err = tx.ExecContext(ctx, `WITH flattened AS (
 SELECT agent_id,date_bin('5 minutes',bucket_at,'1970-01-01'::timestamptz) AS bucket,key,
 sum((value->>'sum')::double precision) AS total,sum((value->>'count')::int) AS n,
 min((value->>'min')::double precision) AS low,max((value->>'max')::double precision) AS high
 FROM metric_rollups CROSS JOIN LATERAL jsonb_each(stats)
 WHERE resolution=60 AND bucket_at >= $1 AND bucket_at < $2 GROUP BY agent_id,bucket,key
) INSERT INTO metric_rollups(agent_id,bucket_at,resolution,stats)
 SELECT agent_id,bucket,300,jsonb_object_agg(key,jsonb_build_object('sum',total,'count',n,'min',low,'max',high)) FROM flattened GROUP BY agent_id,bucket
 ON CONFLICT(agent_id,bucket_at,resolution) DO UPDATE SET stats=EXCLUDED.stats`, oldest, week); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM agent_metrics WHERE sampled_at < $1", recent); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM metric_rollups WHERE bucket_at < $1 OR (resolution=60 AND bucket_at < $2)", oldest, week); err != nil {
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
