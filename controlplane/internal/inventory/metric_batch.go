package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// A sealed minute is immutable until its transaction is resolved. In
// particular the baseline belongs to this batch, not the live Agent.
type metricBatch struct {
	minute    time.Time
	seen      time.Time
	latest    *metricSnapshot
	rows      []PendingSample
	uncertain bool
}

func (b *metricBatch) size() int {
	n := 256 + len(b.rows)*512
	if b.latest != nil {
		n += b.latest.details.size() + b.latest.metricCheckpoint.size()
	}
	return n
}

func lockAgent(ctx context.Context, tx *sql.Tx, agent string) (idgen.ID, error) {
	var host idgen.ID
	err := tx.QueryRowContext(ctx, `SELECT host_id FROM agents WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, agent).Scan(&host)
	return host, err
}

// A slow history INSERT must not hold the exclusive Agent lock needed
// by terminal, tunnel and AI admission. The conditional UPDATE at the end
// locks and revalidates the binding. Losing that race rolls back all rows.
func (b *metricBatch) write(ctx context.Context, tx *sql.Tx, agent string, host idgen.ID) error {
	if b.latest != nil {
		if err := b.writeSamples(ctx, tx, agent); err != nil {
			return err
		}
	}
	var updated string
	return tx.QueryRowContext(ctx, `UPDATE agents
        SET last_seen_at=greatest(last_seen_at,$3),updated_at=clock_timestamp()
        WHERE id=$1 AND host_id=$2 AND revoked_at IS NULL RETURNING id`, agent, host, b.seen).Scan(&updated)
}

var errSuperseded = errors.New("a newer metric checkpoint already exists")

func (b *metricBatch) writeSamples(ctx context.Context, tx *sql.Tx, agent string) error {
	m := b.latest
	details, err := m.details.json()
	if err != nil {
		return err
	}
	var baseline []byte
	if m.network.Last != nil || m.network.networkBaseline != nil {
		baseline, err = json.Marshal(m.network)
		if err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO agent_metric_latest(agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds,details,network_reported_at,network_counter_baseline)
        VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8::bigint,0),$9)
        ON CONFLICT (agent_id) DO UPDATE SET sampled_at=EXCLUDED.sampled_at, cpu_usage=EXCLUDED.cpu_usage,
            memory_usage=EXCLUDED.memory_usage,disk_usage=EXCLUDED.disk_usage,
            uptime_seconds=EXCLUDED.uptime_seconds,details=EXCLUDED.details,
            network_reported_at=EXCLUDED.network_reported_at,network_counter_baseline=EXCLUDED.network_counter_baseline
        WHERE agent_metric_latest.sampled_at<=EXCLUDED.sampled_at`,
		agent, m.SampledAt, m.CPUUsage, m.MemoryUsage, m.DiskUsage, m.UptimeSecs, details, m.reported, baseline)
	if err != nil {
		return err
	}

	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errSuperseded
	}

	var query strings.Builder
	query.WriteString(`INSERT INTO agent_metric_samples (
        id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,disk_mount,
        swap,load1,load5,load15,connections,tcp_connections,udp_connections,processes,
        net_uplink_send,net_uplink_recv,partial_send,partial_recv,net_sent_bytes,net_received_bytes,net_interval_start
    ) VALUES `)
	args := make([]any, 0, len(b.rows)*22)
	for i, r := range b.rows {
		if i > 0 {
			query.WriteByte(',')
		}
		query.WriteByte('(')
		values := []any{r.ID, agent, r.SampledAt, r.CPU, r.Memory, r.Disk, r.Mount,
			r.Swap, r.Load1, r.Load5, r.Load15, r.Connections, r.TCP, r.UDP, r.Processes,
			r.Send, r.Recv, r.PartialSend, r.PartialRecv, r.Sent, r.Received, r.From}
		for j, value := range values {
			if j > 0 {
				query.WriteByte(',')
			}
			query.WriteByte('$')
			query.WriteString(strconv.Itoa(len(args) + 1))
			// NUMERIC(20,0) must round-trip the full unsigned counter.
			if v, ok := value.(*uint64); ok {
				query.WriteString("::text::numeric")
				value = nil
				if v != nil {
					value = strconv.FormatUint(*v, 10)
				}
			}
			args = append(args, value)
		}
		query.WriteByte(')')
	}
	_, err = tx.ExecContext(ctx, query.String(), args...)
	return err
}

// Reconcile under the same identity lock as admission. A previous COMMIT
// must have finished before we can take this lock on a different session.
func (b *metricBatch) committed(ctx context.Context, tx *sql.Tx, agent string) (bool, error) {
	var seen bool
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(last_seen_at >= $2,false) FROM agents WHERE id=$1`, agent, b.seen).Scan(&seen); err != nil {
		return false, err
	}
	if b.latest == nil {
		return seen, nil
	}
	ids := make([]int64, len(b.rows))
	for i, r := range b.rows {
		ids[i] = int64(r.ID)
	}
	var n int
	var latest bool
	err := tx.QueryRowContext(ctx, `SELECT count(*), EXISTS (SELECT 1 FROM agent_metric_latest WHERE agent_id=$1 AND sampled_at >= $3)
        FROM agent_metric_samples WHERE agent_id=$1 AND id=ANY($2::bigint[])`, agent, ids, b.latest.SampledAt).Scan(&n, &latest)
	if err != nil || n == 0 {
		return false, err
	}
	if !seen || !latest || n != len(ids) {
		return false, errors.New("inconsistent metric commit evidence")
	}
	return true, nil
}

func (s *Store) reconcileBatch(ctx context.Context, agent string, host idgen.ID, b *metricBatch) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	bound, err := lockAgent(ctx, tx, agent)
	if err != nil {
		return false, err
	}
	if bound != host {
		return false, sql.ErrNoRows
	}
	return b.committed(ctx, tx, agent)
}

func (s *Store) commitBatch(ctx context.Context, agent string, host idgen.ID, b *metricBatch) error {
	if b.uncertain {
		done, err := s.reconcileBatch(ctx, agent, host, b)
		if err != nil || done {
			return err
		}
		b.uncertain = false
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if b.latest != nil {
		if err := lockMetricWriter(ctx, tx, agent); err != nil {
			return err
		}
	}
	if err := b.write(ctx, tx, agent, host); err != nil {
		return err
	}
	err = tx.Commit()
	b.uncertain = err != nil
	return err
}

// SaveMetrics performs a synchronous, standalone import. Live streams use
// AcceptMetric and never wait on this transaction.
func (s *Store) SaveMetrics(ctx context.Context, agent string, m Metric) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	host, err := lockAgent(ctx, tx, agent)
	if err != nil {
		return err
	}
	previous, err := readBaseline(ctx, tx, agent, host)
	if err != nil {
		return err
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	row, snapshot, err := prepareSample(agent, host, m, at)
	if err != nil {
		return err
	}
	row.ID = s.ids.NewID()
	snapshot.advance(previous, &row, m)
	b := metricBatch{seen: at, latest: snapshot, rows: []PendingSample{row}}
	if err = b.write(ctx, tx, agent, host); err != nil {
		return fmt.Errorf("写入指标失败: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.observeMetric(agent, at, snapshot.disk, m)
	s.dashboard.sampleAccepted(host, at)
	return nil
}
