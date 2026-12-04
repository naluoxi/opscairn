package inventory

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

// SmartObservation excludes device paths, serials, raw output and free-form backend messages.
// Counters remain exact decimal strings through persistence and JSON.
var smartDecimal = regexp.MustCompile(`^-?[0-9]{1,100}(\.[0-9]{1,6})?$`)
var smartInteger = regexp.MustCompile(`^[0-9]{1,100}$`)

type SmartObservation struct {
	Continuity       idgen.ID                    `json:"continuity"`
	SamplingVersion  string                      `json:"sampling_version"`
	ReceivedAt       time.Time                   `json:"received_at"`
	StreamGeneration idgen.Long                  `json:"stream_generation,omitempty"`
	SampleSequence   idgen.Long                  `json:"sample_sequence,omitempty"`
	ID               idgen.ID                    `json:"id"`
	AgentID          string                      `json:"agent_id"`
	DeviceID         string                      `json:"device_id"`
	PolicyRevision   idgen.Long                  `json:"policy_revision"`
	Family           string                      `json:"family"`
	At               time.Time                   `json:"at"`
	ExpiresAt        time.Time                   `json:"expires_at"`
	IdentityQuality  string                      `json:"identity_quality"`
	Protocol         string                      `json:"protocol"`
	Media            string                      `json:"media"`
	Health           string                      `json:"health"`
	Metrics          map[string]diskhealth.Value `json:"metrics"`
	SelfTest         diskhealth.SelfTest         `json:"self_test"`
}

type SmartHistoryPage struct {
	Items []SmartObservation `json:"items"`
	Next  string             `json:"next"`
}

type SmartHistoryDevice struct {
	ID              string    `json:"id"`
	Protocol        string    `json:"protocol"`
	IdentityQuality string    `json:"identity_quality"`
	LastAt          time.Time `json:"last_at"`
}

type smartCursor struct {
	At time.Time `json:"at"`
	ID idgen.ID  `json:"id"`
}

func (s *Store) saveSmartHistory(ctx context.Context, tx *sql.Tx, host idgen.ID, agent string, snapshot diskhealth.Snapshot, previous []diskhealth.Disk, previousSequence int64, upload SmartUpload) error {
	now := upload.ReceivedAt
	generation := upload.Generation
	var sequence int64
	if upload.Sequenced {
		sequence = snapshot.CollectionSequence
	}
	disks := snapshot.Disks
	// Every discovered-set disappearance is a durable continuity break.
	for _, d := range previous {
		found := false
		for _, present := range snapshot.Disks {
			if present.ID == d.ID {
				found = true
				break
			}
		}
		if !found {
			d.Status = "unknown"
			disks = append(disks, d)
		}
	}
	for _, disk := range disks {
		if disk.Status != "ok" || snapshot.Status == "unavailable" {
			if err := s.saveSmartGap(ctx, tx, host, agent, snapshot.PolicyRevision, snapshot.SamplingVersion, disk, now, "gap", generation, sequence); err != nil {
				return err
			}
			continue
		}
		if disk.Status != "ok" || (disk.IdentityQuality != "serial" && disk.IdentityQuality != "wwn" && disk.IdentityQuality != "path") {
			continue
		}
		temperatureConfirmed := disk.TemperatureStatus == "ok" || (snapshot.SamplingVersion == "" && disk.TemperatureAt != nil && disk.SampledAt != nil && disk.TemperatureAt.Equal(*disk.SampledAt))
		temperature := disk.Metrics["temperature"]
		temperatureConfirmed = temperatureConfirmed && temperature.Status == "ok" && temperature.Value != nil && validSmartDecimal("temperature", *temperature.Value)
		if !temperatureConfirmed {
			if err := s.saveSmartGap(ctx, tx, host, agent, snapshot.PolicyRevision, snapshot.SamplingVersion, disk, now, "temperature_gap", generation, sequence); err != nil {
				return err
			}
		}
		for _, family := range []string{"full", "temperature"} {
			at, expires := disk.SampledAt, disk.ExpiresAt
			observedSequence := disk.FullSequence
			if family == "temperature" {
				if !temperatureConfirmed {
					continue
				}
				at, expires = disk.TemperatureAt, disk.TemperatureExpiresAt
				observedSequence = disk.TemperatureSequence
			}
			if at == nil || expires == nil || expires.Sub(*at) < time.Microsecond || expires.Sub(*at) > 7*24*time.Hour {
				continue
			}
			if upload.Sequenced && observedSequence <= previousSequence ||
				!upload.Sequenced && (at.After(now.Add(time.Minute)) || at.Before(now.Add(-MaxHistory))) {
				continue
			}
			if !upload.Sequenced {
				observedSequence = 0
			}
			var continuity idgen.ID
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT id FROM disk_health_samples WHERE agent_id=$1 AND device_id=$2 AND policy_revision=$3 AND (family='gap' OR ($4='temperature' AND family='temperature_gap')) ORDER BY stream_generation DESC NULLS LAST,sample_sequence DESC,received_at DESC,id DESC LIMIT 1),0)`, agent, disk.ID, snapshot.PolicyRevision, family).Scan(&continuity); err != nil {
				return err
			}
			metrics := disk.Metrics
			if family == "full" {
				if disk.FullMetrics != nil {
					metrics = disk.FullMetrics
				} else if disk.TemperatureAt == nil || !disk.SampledAt.Equal(*disk.TemperatureAt) {
					continue
				}
			}
			point := SmartObservation{AgentID: agent, DeviceID: disk.ID, PolicyRevision: idgen.Long(snapshot.PolicyRevision), Family: family,
				Continuity: continuity, SamplingVersion: snapshot.SamplingVersion, At: *at, ExpiresAt: *expires, IdentityQuality: disk.IdentityQuality, Protocol: disk.Protocol, Media: disk.Media,
				Health: disk.FullHealth, Metrics: map[string]diskhealth.Value{}}
			if point.Health == "" && disk.TemperatureAt != nil && disk.SampledAt != nil && disk.TemperatureAt.Equal(*disk.SampledAt) {
				point.Health = disk.Health
			}
			switch point.Health {
			case "healthy", "warning", "critical":
			default:
				point.Health = "unknown"
			}
			for _, key := range diskhealth.MetricKeys {
				if family == "temperature" && key != "temperature" {
					continue
				}
				if family == "full" && key == "temperature" {
					continue
				}
				v, ok := metrics[key]
				if !ok || v.Status != "ok" || v.Value == nil {
					continue
				}
				if !validSmartDecimal(key, *v.Value) {
					continue
				}
				v.Source = ""
				v.Unit = smartUnit(key)
				point.Metrics[key] = v
			}
			if family == "temperature" && point.Metrics["temperature"].Value == nil {
				continue
			}
			if family == "full" {
				point.SelfTest = diskhealth.SelfTest{Status: "unknown"}
				if disk.SelfTest.Status == "ok" && (disk.SelfTest.Outcome == "passed" || disk.SelfTest.Outcome == "failed") {
					point.SelfTest.Status = "ok"
					point.SelfTest.Outcome = disk.SelfTest.Outcome
				}
				if disk.SelfTest.Hours != nil && smartInteger.MatchString(*disk.SelfTest.Hours) {
					point.SelfTest.Hours = disk.SelfTest.Hours
				}
			}
			switch strings.ToLower(point.Protocol) {
			case "nvme":
				point.Protocol = "NVMe"
			case "ata":
				point.Protocol = "ATA"
			default:
				point.Protocol = "unknown"
			}
			switch point.Media {
			case "hdd", "ssd", "nvme":
			default:
				point.Media = "unknown"
			}
			data, err := json.Marshal(point)
			if err != nil {
				return err
			}
			// Legacy payloads have no per-family marker to distinguish cached reads.
			_, err = tx.ExecContext(ctx, `INSERT INTO disk_health_samples(id,host_id,agent_id,device_id,policy_revision,family,observed_at,expires_at,disk,received_at,stream_generation,sample_sequence)
SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,NULLIF($11::bigint,0),NULLIF($12::bigint,0)
WHERE $12<>0 OR NOT EXISTS (
 SELECT 1 FROM disk_health_samples WHERE agent_id=$3 AND device_id=$4 AND family=$6 AND sample_sequence IS NULL
 AND (observed_at=$7 OR (policy_revision=$5 AND observed_at>$7::timestamptz-interval '5 seconds')))
ON CONFLICT (agent_id,device_id,policy_revision,family,observed_at) WHERE sample_sequence IS NULL DO NOTHING`,
				s.ids.NewID(), host, agent, disk.ID, snapshot.PolicyRevision, family, at, expires, string(data), now, generation, observedSequence)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// The current user and grant are re-read inside the read transaction, with the
// same management lock as grant changes. A previously loaded page is no grant.
func (s *Store) smartReadTx(ctx context.Context, actor *auth.User, host idgen.ID) (*sql.Tx, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, authz.ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(140017055)`); err == nil {
		var allowed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users u JOIN hosts h ON h.id=$2 WHERE u.id=$1 AND u.enabled AND (u.role='admin' OR EXISTS(SELECT 1 FROM host_grants g WHERE g.user_id=u.id AND g.host_id=h.id)))`, actor.ID, host).Scan(&allowed)
		if err == nil && !allowed {
			err = authz.ErrDenied
		}
	}
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (s *Store) SmartDevices(ctx context.Context, actor *auth.User, host idgen.ID) ([]SmartHistoryDevice, error) {
	tx, err := s.smartReadTx(ctx, actor, host)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT device_id,disk->>'protocol',disk->>'identity_quality',received_at FROM (
 SELECT DISTINCT ON(device_id) device_id,disk,received_at FROM disk_health_samples
 WHERE host_id=$1 AND family IN ('full','temperature') AND received_at>=clock_timestamp()-interval '720 hours'
 ORDER BY device_id,received_at DESC,id DESC) d ORDER BY received_at DESC,device_id LIMIT 128`, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SmartHistoryDevice{}
	for rows.Next() {
		var d SmartHistoryDevice
		if err := rows.Scan(&d.ID, &d.Protocol, &d.IdentityQuality, &d.LastAt); err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

func (s *Store) SmartHistory(ctx context.Context, actor *auth.User, host idgen.ID, device string, start, end time.Time, cursor string, limit int) (SmartHistoryPage, error) {
	return s.smartHistory(ctx, actor, host, device, start, end, cursor, limit, false)
}

func (s *Store) SmartFullHistory(ctx context.Context, actor *auth.User, host idgen.ID, device string, start, end time.Time, cursor string, limit int) (SmartHistoryPage, error) {
	return s.smartHistory(ctx, actor, host, device, start, end, cursor, limit, true)
}

func (s *Store) smartHistory(ctx context.Context, actor *auth.User, host idgen.ID, device string, start, end time.Time, cursor string, limit int, fullOnly bool) (SmartHistoryPage, error) {
	page := SmartHistoryPage{Items: []SmartObservation{}}
	if !diskhealth.ValidID(device) || !end.After(start) || end.Sub(start) > MaxHistory || limit < 1 || limit > 200 || len(cursor) > 256 {
		return page, ErrInvalid
	}
	var before smartCursor
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(b, &before) != nil || before.At.IsZero() || before.ID <= 0 {
			return page, ErrInvalid
		}
	}
	tx, err := s.smartReadTx(ctx, actor, host)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,received_at,COALESCE(stream_generation,0),COALESCE(sample_sequence,0),disk FROM disk_health_samples WHERE host_id=$1 AND device_id=$2
AND received_at>=$3 AND received_at<=$4 AND received_at>=clock_timestamp()-interval '720 hours'
AND ($5::bigint=0 OR (received_at,id)<($6,$5)) AND (NOT $8::boolean OR family='full')
ORDER BY received_at DESC,id DESC LIMIT $7`, host, device, start, end, before.ID, before.At, limit+1, fullOnly)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var point SmartObservation
		var id idgen.ID
		var received time.Time
		var generation, sequence idgen.Long
		var data []byte
		if err := rows.Scan(&id, &received, &generation, &sequence, &data); err != nil {
			return page, err
		}
		if err := json.Unmarshal(data, &point); err != nil {
			return page, err
		}
		point.ID, point.ReceivedAt = id, received
		point.StreamGeneration, point.SampleSequence = generation, sequence
		page.Items = append(page.Items, point)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[limit-1]
		b, _ := json.Marshal(smartCursor{last.ReceivedAt, last.ID})
		page.Next = base64.RawURLEncoding.EncodeToString(b)
	}
	return page, nil
}

func retainSmartHistory(ctx context.Context, tx *sql.Tx, now time.Time) error {
	// Keep actual first/last/minimum/maximum temperature observations in each
	// five-minute historical bucket; retained points retain original timestamps.
	_, err := tx.ExecContext(ctx, `WITH ranked AS (
 SELECT id,row_number() OVER w1 AS first_n,row_number() OVER w2 AS last_n,
 row_number() OVER w3 AS low_n,row_number() OVER w4 AS high_n
 FROM disk_health_samples WHERE family='temperature' AND received_at<$1 AND received_at>=$2
 WINDOW bucket AS (PARTITION BY agent_id,device_id,policy_revision,stream_generation,COALESCE(disk->>'sampling_version',''),COALESCE(disk->>'continuity','0'),date_bin('5 minutes',received_at,'1970-01-01'::timestamptz)),
 w1 AS (bucket ORDER BY received_at,id),
 w2 AS (bucket ORDER BY received_at DESC,id DESC),
 w3 AS (bucket ORDER BY (disk->'metrics'->'temperature'->>'value')::numeric,received_at,id),
 w4 AS (bucket ORDER BY (disk->'metrics'->'temperature'->>'value')::numeric DESC,received_at,id)
) DELETE FROM disk_health_samples WHERE id IN (SELECT id FROM ranked WHERE first_n>1 AND last_n>1 AND low_n>1 AND high_n>1)`, now.Add(-24*time.Hour), now.Add(-MaxHistory))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM disk_health_samples WHERE received_at<$1`, now.Add(-MaxHistory))
	return err
}

func smartUnit(key string) string {
	switch key {
	case "temperature", "controller_temperature":
		return "celsius"
	case "remaining_life", "available_spare", "available_spare_threshold":
		return "percent"
	case "bytes_written", "bytes_read":
		return "bytes"
	case "power_on_hours":
		return "hours"
	case "warning_temp_minutes", "critical_temp_minutes":
		return "minutes"
	case "critical_warning":
		return "bitmask"
	default:
		return "count"
	}
}

// A gap records server-observed loss of usable data, never a hardware reading.
// It survives evaluator delays/restarts and is deduplicated while unavailable.
func (s *Store) saveSmartGap(ctx context.Context, tx *sql.Tx, host idgen.ID, agent string, revision int64, sampling string, disk diskhealth.Disk, now time.Time, gapFamily string, generation, sequence int64) error {
	var family string
	err := tx.QueryRowContext(ctx, `SELECT family FROM disk_health_samples WHERE agent_id=$1 AND device_id=$2 AND policy_revision=$3 AND ($4='gap' OR family IN ('temperature','gap','temperature_gap')) ORDER BY stream_generation DESC NULLS LAST,sample_sequence DESC,received_at DESC,id DESC LIMIT 1`, agent, disk.ID, revision, gapFamily).Scan(&family)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if family == gapFamily || (gapFamily == "temperature_gap" && family == "gap") {
		return nil
	}
	point := SmartObservation{
		AgentID:         agent,
		DeviceID:        disk.ID,
		PolicyRevision:  idgen.Long(revision),
		Family:          gapFamily,
		At:              now,
		ExpiresAt:       now.Add(time.Nanosecond),
		SamplingVersion: sampling,
		IdentityQuality: "path",
		Protocol:        "unknown",
		Health:          "unknown",
		Metrics:         map[string]diskhealth.Value{},
	}
	data, err := json.Marshal(point)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO disk_health_samples(id,host_id,agent_id,device_id,policy_revision,family,observed_at,expires_at,disk,received_at,stream_generation,sample_sequence)
VALUES($1,$2,$3,$4,$5,$8,$6,$6::timestamptz+interval '1 microsecond',$7,$6,NULLIF($9::bigint,0),NULLIF($10::bigint,0))
ON CONFLICT (agent_id,device_id,policy_revision,family,observed_at) WHERE sample_sequence IS NULL DO NOTHING`,
		s.ids.NewID(), host, agent, disk.ID, revision, now, string(data), gapFamily, generation, sequence)
	return err
}

func validSmartDecimal(key, value string) bool {
	if !smartDecimal.MatchString(value) {
		return false
	}
	if key == "temperature" || key == "controller_temperature" {
		n, ok := new(big.Rat).SetString(value)
		return ok && n.Cmp(big.NewRat(-100, 1)) >= 0 && n.Cmp(big.NewRat(200, 1)) <= 0
	}
	if !smartInteger.MatchString(value) {
		return false
	}
	if key == "remaining_life" || key == "available_spare" || key == "available_spare_threshold" {
		n, _ := new(big.Int).SetString(value, 10)
		return n.Cmp(big.NewInt(100)) <= 0
	}
	return true
}
