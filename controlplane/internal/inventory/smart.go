package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

type SmartCurrent struct {
	Revision    int64               `json:"-"`
	Enabled     bool                `json:"enabled"`
	PolicyState string              `json:"policy_state"`
	AgentID     string              `json:"agent_id,omitempty"`
	ReceivedAt  *time.Time          `json:"received_at"`
	Snapshot    diskhealth.Snapshot `json:"snapshot"`
}

type SmartUpload struct {
	Generation int64
	Sequence   int64 // Connect envelope sequence, also available on legacy Agents.
	Sequenced  bool
	ReceivedAt time.Time
}

// BeginSmartStream fences off previous writers across Panel processes.
func (s *Store) BeginSmartStream(ctx context.Context, agentID string) (int64, error) {
	var generation int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO agent_smart_streams(agent_id,generation)
SELECT id,1 FROM agents WHERE id=$1 AND revoked_at IS NULL FOR SHARE
ON CONFLICT(agent_id) DO UPDATE SET generation=agent_smart_streams.generation+1,last_sequence=0
RETURNING generation`, agentID).Scan(&generation)
	return generation, err
}

func (s *Store) SaveSmart(ctx context.Context, agentID string, data []byte) error {
	_, err := s.saveSmart(ctx, agentID, data, SmartUpload{})
	return err
}

// SaveSmartUpload reports whether the snapshot committed. An obsolete policy,
// identity or sequence is ignored without becoming a deduplication baseline.
func (s *Store) SaveSmartUpload(ctx context.Context, agentID string, data []byte, upload SmartUpload) (bool, error) {
	if upload.Generation <= 0 || upload.Sequence <= 0 || upload.ReceivedAt.IsZero() {
		return false, errors.New("invalid SMART upload metadata")
	}
	return s.saveSmart(ctx, agentID, data, upload)
}

func (s *Store) saveSmart(ctx context.Context, agentID string, data []byte, upload SmartUpload) (bool, error) {
	var snapshot diskhealth.Snapshot
	if len(data) > diskhealth.MaxBytes || json.Unmarshal(data, &snapshot) != nil || len(snapshot.Disks) > diskhealth.MaxDevices || len(snapshot.Version) > 256 || (snapshot.SamplingVersion != "" && !diskhealth.ValidID(snapshot.SamplingVersion)) {
		return false, errors.New("invalid SMART snapshot")
	}
	if snapshot.Status != "ok" && snapshot.Status != "partial" && snapshot.Status != "unavailable" {
		return false, errors.New("invalid SMART status")
	}
	sequence := upload.Sequence
	if upload.Sequenced {
		sequence = snapshot.CollectionSequence
		if sequence <= 0 {
			return false, errors.New("invalid SMART collection sequence")
		}
	}
	seen := map[string]bool{}
	for _, d := range snapshot.Disks {
		if !diskhealth.ValidID(d.ID) || seen[d.ID] || len(d.Metrics) > 64 || len(d.FullMetrics) > 64 || len(d.Sensors) > 8 {
			return false, errors.New("invalid SMART device")
		}
		if len(d.Path) > 256 || len(d.Model) > 512 || len(d.Serial) > 256 || len(d.Protocol) > 64 {
			return false, errors.New("invalid SMART metadata")
		}
		if d.Health != "healthy" && d.Health != "warning" && d.Health != "critical" && d.Health != "unknown" {
			return false, errors.New("invalid SMART health")
		}
		if d.FullReceivedAt != nil || d.TemperatureReceivedAt != nil {
			return false, errors.New("invalid SMART receipt metadata")
		}
		if upload.Sequenced && (d.FullSequence < 0 || d.FullSequence > sequence ||
			d.TemperatureSequence < 0 || d.TemperatureSequence > sequence) {
			return false, errors.New("invalid SMART observation sequence")
		}
		for _, value := range d.Metrics {
			if value.Value != nil && len(*value.Value) > 128 {
				return false, errors.New("invalid SMART value")
			}
		}
		seen[d.ID] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Match retirement's Host→Agent order; this transaction owns admission.
	var host idgen.ID
	err = tx.QueryRowContext(ctx, `SELECT h.id FROM hosts h WHERE h.id=(SELECT host_id FROM agents WHERE id=$1 AND revoked_at IS NULL)
AND h.smart_enabled AND h.smart_revision=$2 FOR SHARE OF h`, agentID, snapshot.PolicyRevision).Scan(&host)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var admitted string
	err = tx.QueryRowContext(ctx, `SELECT id FROM agents WHERE id=$1 AND host_id=$2 AND revoked_at IS NULL
AND id=(SELECT id FROM agents WHERE host_id=$2 AND revoked_at IS NULL ORDER BY created_at DESC,id LIMIT 1) FOR SHARE`, agentID, host).Scan(&admitted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Snapshot writes for one source are ordered, including simultaneous uploads.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,140017090))`, agentID); err != nil {
		return false, err
	}
	if upload.Generation != 0 {
		var accepted int64
		err = tx.QueryRowContext(ctx, `UPDATE agent_smart_streams SET last_sequence=$3
WHERE agent_id=$1 AND generation=$2 AND last_sequence<$3 RETURNING last_sequence`, agentID, upload.Generation, sequence).Scan(&accepted)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	var previous []byte
	var previousGeneration int64
	err = tx.QueryRowContext(ctx, `SELECT snapshot,COALESCE(stream_generation,0) FROM agent_disk_health_latest WHERE agent_id=$1`, agentID).Scan(&previous, &previousGeneration)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var old diskhealth.Snapshot
	if len(previous) > 0 {
		if err = json.Unmarshal(previous, &old); err != nil {
			return false, err
		}
		if upload.Generation == 0 && !snapshot.SampledAt.IsZero() && !old.SampledAt.IsZero() && snapshot.SampledAt.Before(old.SampledAt) {
			return false, nil
		}
	}
	if upload.ReceivedAt.IsZero() {
		if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&upload.ReceivedAt); err != nil {
			return false, err
		}
	}
	var previousSnapshot diskhealth.Snapshot
	if upload.Sequenced {
		if previousGeneration == upload.Generation {
			previousSnapshot = old
		}
		if err := setSmartReceipts(ctx, tx, agentID, upload, &snapshot, previousSnapshot); err != nil {
			return false, err
		}
		data, err = json.Marshal(snapshot)
		if err != nil {
			return false, err
		}
	}
	if err = s.saveSmartHistory(ctx, tx, host, agentID, snapshot, old.Disks, previousSnapshot.CollectionSequence, upload); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO agent_disk_health_latest(agent_id,snapshot,received_at,stream_generation)
VALUES($1,$2::jsonb,$3,NULLIF($4::bigint,0)) ON CONFLICT(agent_id) DO UPDATE SET
received_at=EXCLUDED.received_at,snapshot=EXCLUDED.snapshot,stream_generation=EXCLUDED.stream_generation`, agentID, string(data), upload.ReceivedAt, upload.Generation); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func setSmartReceipts(ctx context.Context, tx *sql.Tx, agentID string, upload SmartUpload, snapshot *diskhealth.Snapshot, previous diskhealth.Snapshot) error {
	byID := make(map[string]diskhealth.Disk, len(previous.Disks))
	for _, disk := range previous.Disks {
		byID[disk.ID] = disk
	}
	for i := range snapshot.Disks {
		disk := &snapshot.Disks[i]
		old := byID[disk.ID]
		receipt := func(family string, sequence, prior int64, received *time.Time) (*time.Time, error) {
			if sequence > previous.CollectionSequence {
				return &upload.ReceivedAt, nil
			}
			if sequence == prior && received != nil && snapshot.PolicyRevision == previous.PolicyRevision {
				return received, nil
			}
			// A discovery gap can remove this disk from the latest snapshot.
			// Recover the original receipt, never extend a cached reading's life.
			var original time.Time
			err := tx.QueryRowContext(ctx, `SELECT received_at FROM disk_health_samples
WHERE agent_id=$1 AND device_id=$2 AND stream_generation=$3 AND sample_sequence=$4 AND family=$5 AND policy_revision=$6`,
				agentID, disk.ID, upload.Generation, sequence, family, snapshot.PolicyRevision).Scan(&original)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			return &original, err
		}
		var err error
		if disk.FullSequence > 0 {
			disk.FullReceivedAt, err = receipt("full", disk.FullSequence, old.FullSequence, old.FullReceivedAt)
			if err != nil {
				return err
			}
			if disk.FullReceivedAt == nil {
				disk.ExpiresAt = nil
			}
		}
		if disk.TemperatureSequence > 0 && disk.TemperatureStatus == "ok" {
			disk.TemperatureReceivedAt, err = receipt("temperature", disk.TemperatureSequence, old.TemperatureSequence, old.TemperatureReceivedAt)
			if err != nil {
				return err
			}
			if disk.TemperatureReceivedAt == nil {
				disk.TemperatureExpiresAt = nil
			}
		}
	}
	return nil
}

func (s *Store) Smart(ctx context.Context, host idgen.ID) (SmartCurrent, error) {
	result := SmartCurrent{Snapshot: diskhealth.Snapshot{Status: "not_collected", Disks: []diskhealth.Disk{}}}
	if err := s.db.QueryRowContext(ctx, "SELECT smart_enabled,smart_revision FROM hosts WHERE id=$1", host).Scan(&result.Enabled, &result.Revision); err != nil {
		return result, err
	}
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT a.id,l.received_at,l.snapshot FROM agents a
LEFT JOIN agent_disk_health_latest l ON l.agent_id=a.id WHERE a.host_id=$1 AND a.revoked_at IS NULL ORDER BY a.created_at DESC,a.id LIMIT 1`, host).Scan(&result.AgentID, &result.ReceivedAt, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if len(data) == 0 {
		return result, nil
	}
	err = json.Unmarshal(data, &result.Snapshot)
	for i := range result.Snapshot.Disks {
		d := &result.Snapshot.Disks[i]
		deadline := d.ExpiresAt
		if deadline != nil && d.FullReceivedAt != nil && d.SampledAt != nil {
			at := d.FullReceivedAt.Add(deadline.Sub(*d.SampledAt))
			deadline = &at
		}
		d.Stale = !result.Enabled || deadline == nil || !time.Now().Before(*deadline)
	}
	return result, err
}

// SmartPolicy reads only persisted policy for the authenticated Agent's current asset.
func (s *Store) SmartPolicy(ctx context.Context, agentID string) (bool, int64, error) {
	var enabled bool
	var revision int64
	err := s.db.QueryRowContext(ctx, `SELECT h.smart_enabled,h.smart_revision FROM hosts h JOIN agents a ON a.host_id=h.id WHERE a.id=$1 AND a.revoked_at IS NULL`, agentID).Scan(&enabled, &revision)
	return enabled, revision, err
}
