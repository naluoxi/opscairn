package inventory

import (
	"context"
	"database/sql"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// PublicNode is the overview projection. It contains no inventory,
// connection or Agent identity and never serializes raw telemetry JSON.
type PublicNode struct {
	Key         string      `json:"key"`
	Name        string      `json:"name"`
	Icon        string      `json:"icon"`
	Online      bool        `json:"online"`
	ReportedAt  *time.Time  `json:"reported_at,omitempty"`
	Uptime      *idgen.Long `json:"uptime_seconds,omitempty"`
	CPU         *float64    `json:"cpu,omitempty"`
	Memory      *float64    `json:"memory,omitempty"`
	Disk        *float64    `json:"disk,omitempty"`
	Sent        *string     `json:"bytes_sent,omitempty"`
	Received    *string     `json:"bytes_recv,omitempty"`
	SendRate    *float64    `json:"send_rate,omitempty"`
	ReceiveRate *float64    `json:"recv_rate,omitempty"`
}

// Additional facts are published only for a selected node's detail page.
type monitorDetailFacts struct {
	System         string           `json:"system,omitempty"`
	MemoryCapacity *monitorCapacity `json:"memory_capacity,omitempty"`
	DiskCapacity   *monitorCapacity `json:"disk_capacity,omitempty"`
	Load           *[3]float64      `json:"load,omitempty"`
}

type monitorCapacity struct {
	Used  string `json:"used"`
	Total string `json:"total"`
}

type monitorNodeDetail struct {
	PublicNode
	monitorDetailFacts
}

const monitorSources = ` FROM public_monitor_nodes n
	JOIN hosts h ON h.id=n.host_id AND h.removed_at IS NULL
	LEFT JOIN LATERAL (SELECT id,agent_os,last_seen_at FROM agents
		WHERE host_id=h.id AND revoked_at IS NULL ORDER BY created_at DESC,id LIMIT 1) a ON true `

// An explicitly selected host can await its first report. A retired identity
// cannot continue serving its last sample or history through the public page.
const monitorEligible = ` (a.id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM agents WHERE host_id=h.id)) `

func (s *Store) publicRead(ctx context.Context) (*sql.Tx, error) {
	// The history statement must see commits after the pending snapshot,
	// even if this connection defaults to repeatable read. The final
	// identity check also needs a fresh view after the aggregate.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	var enabled bool
	err = tx.QueryRowContext(ctx, "SELECT enabled FROM public_monitor_settings WHERE singleton AND enabled FOR SHARE").Scan(&enabled)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

type PublicTrendPoint struct {
	Maximum      map[string]float64 `json:"maximum,omitempty"`
	At           time.Time          `json:"at"`
	Resolution   int                `json:"resolution"`
	Values       map[string]float64 `json:"values"`
	BucketStart  time.Time          `json:"bucket_start,omitzero"`
	BucketEnd    time.Time          `json:"bucket_end,omitzero"`
	NetworkBytes *NetworkBytes      `json:"network_bytes,omitempty"`
}

func (s *Store) PublicHistory(ctx context.Context, key string, start, end time.Time) ([]PublicTrendPoint, error) {
	tx, err := s.publicRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var host idgen.ID
	var agent *string
	err = tx.QueryRowContext(ctx, "SELECT h.id,a.id"+monitorSources+" WHERE n.public_key=$1 AND "+monitorEligible, key).Scan(&host, &agent)
	if err != nil {
		return nil, err
	}
	out := []PublicTrendPoint{}
	if agent == nil {
		return out, nil
	}
	points, err := s.queryHistory(ctx, tx, host, *agent, start, end, true)
	if err != nil {
		return nil, err
	}
	// Recheck retirement/removal if a long history read overlapped either.
	var active bool
	err = tx.QueryRowContext(ctx, "SELECT true"+monitorSources+" WHERE n.public_key=$1 AND a.id=$2", key, *agent).Scan(&active)
	if err != nil {
		return nil, err
	}
	for _, point := range points {
		values := make(map[string]float64, 5)
		for _, key := range []string{"cpu", "memory", "disk", "net_uplink_send", "net_uplink_recv"} {
			if v, ok := point.Values[key]; ok {
				values[key] = v
			}
		}
		maximum := make(map[string]float64, 2)
		for _, key := range []string{"net_uplink_send", "net_uplink_recv"} {
			if v, ok := point.Maximum[key]; ok {
				maximum[key] = v
			}
		}
		out = append(out, PublicTrendPoint{At: point.At, BucketStart: point.BucketStart, BucketEnd: point.BucketEnd, Maximum: maximum, Resolution: point.Resolution, Values: values, NetworkBytes: point.NetworkBytes})
	}
	return out, nil
}
