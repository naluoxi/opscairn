package inventory

import (
	"context"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

const smartTemperatureBuckets = 150

// SmartTemperaturePoint is a real observation positioned at Panel receipt time.
// BreakBefore marks a new continuous segment, including the first point.
type SmartTemperaturePoint struct {
	At          time.Time `json:"at"`
	Value       float64   `json:"value"`
	BreakBefore bool      `json:"break_before"`
}

func (s *Store) SmartTemperature(ctx context.Context, actor *auth.User, host idgen.ID, device string, start, end time.Time) ([]SmartTemperaturePoint, error) {
	if !diskhealth.ValidID(device) || !end.After(start) || end.Sub(start) > MaxHistory {
		return nil, ErrInvalid
	}
	tx, err := s.smartReadTx(ctx, actor, host)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Match retainSmartHistory's 24-hour cutoff on the Panel clock. Older
	// observations may be further apart after five-minute retention.
	archiveBefore := time.Now().Add(-24 * time.Hour)

	// Round up strictly so even an observation exactly at end stays inside
	// the last of at most 150 buckets. Determine breaks before choosing
	// representatives so omitted observations cannot bridge a gap.
	bucketSeconds := int(end.Sub(start)/(smartTemperatureBuckets*time.Second)) + 1
	rows, err := tx.QueryContext(ctx, `WITH observations AS (
  SELECT id, received_at, sample_sequence, received_at+(expires_at-observed_at) AS fresh_until,
    CASE WHEN family='temperature' THEN (disk->'metrics'->'temperature'->>'value')::numeric END AS temperature,
    jsonb_build_array(agent_id, policy_revision, stream_generation, COALESCE(disk->>'sampling_version',''), COALESCE(disk->>'continuity','0')) AS source,
    COALESCE(disk->>'identity_quality','') IN ('serial','wwn') AS known_identity
  FROM disk_health_samples
  WHERE host_id=$1 AND device_id=$2 AND received_at BETWEEN $3 AND $4
    AND received_at >= statement_timestamp()-interval '720 hours'
    AND family IN ('temperature','gap','temperature_gap')
), boundaries AS (
  SELECT *,
    CASE WHEN lag(temperature) OVER ordered IS NULL OR NOT known_identity OR NOT lag(known_identity) OVER ordered
      OR source IS DISTINCT FROM lag(source) OVER ordered
      OR sample_sequence <= lag(sample_sequence) OVER ordered
      OR CASE WHEN received_at < $7 THEN received_at > lag(received_at) OVER ordered + interval '6 minutes'
              ELSE received_at > lag(fresh_until) OVER ordered + interval '30 seconds' END
    THEN 1 ELSE 0 END AS new_segment
  FROM observations
  WINDOW ordered AS (ORDER BY received_at,id)
), segmented AS (
  SELECT *, sum(new_segment) OVER (ORDER BY received_at,id ROWS UNBOUNDED PRECEDING) AS segment
  FROM boundaries
), samples AS (
  SELECT *, count(*) OVER () AS point_count,
    date_bin($5::integer * interval '1 second',received_at,$3::timestamptz) AS bucket
  FROM segmented WHERE temperature IS NOT NULL
), ranked AS (
  SELECT *,
    row_number() OVER (PARTITION BY bucket ORDER BY received_at,id) AS first_n,
    row_number() OVER (PARTITION BY bucket ORDER BY received_at DESC,id DESC) AS last_n,
    row_number() OVER (PARTITION BY bucket ORDER BY temperature,received_at,id) AS low_n,
    row_number() OVER (PARTITION BY bucket ORDER BY temperature DESC,received_at,id) AS high_n
  FROM samples
)
SELECT received_at, temperature, segment IS DISTINCT FROM lag(segment) OVER (ORDER BY received_at,id)
FROM ranked
WHERE point_count <= $6 OR first_n=1 OR last_n=1 OR low_n=1 OR high_n=1
ORDER BY received_at,id`, host, device, start, end, bucketSeconds, smartTemperatureBuckets*4, archiveBefore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []SmartTemperaturePoint{}
	for rows.Next() {
		var point SmartTemperaturePoint
		if err := rows.Scan(&point.At, &point.Value, &point.BreakBefore); err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	return points, rows.Err()
}
