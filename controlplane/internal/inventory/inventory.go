// Package inventory 提供资产管理、运行事实查询及指标历史。
// 资产变更复用共享管理授权与事务审计，不授予终端或结构化操作权限。
package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// Metric 是一份指标快照。百分比取值 0–100，与 proto 注释一致。
type Metric struct {
	CPUUsage    float64
	MemoryUsage float64
	DiskUsage   float64
	UptimeSecs  int64
	Details     *agentv1.HostDetails
	ReportUnix  int64
}

// Store 封装指标写入与资产列表聚合。
type Store struct {
	live      liveMonitor
	dashboard dashboardTrafficCache
	db        *sql.DB
	ids       *idgen.Generator
	manager   *authz.Service
	audit     *auth.Service
}

func NewStore(db *sql.DB, ids *idgen.Generator) *Store {
	return &Store{db: db, ids: ids}
}

// An absent measurement stays NULL. In particular, an unpaired uplink rate
// is available to the public node chart but is not a confirmed private series.
type historicalSample struct {
	swap, load1, load5, load15 *float64
	connections, processes     *uint32
	send, recv                 *float64
	partialSend, partialRecv   *float64
}

func sampleFromDetails(d *agentv1.HostDetails) (historicalSample, error) {
	var h historicalSample
	if d == nil {
		return h, nil
	}
	h.connections, h.processes = d.ConnectionCount, d.ProcessCount
	if d.Swap != nil {
		h.swap = &d.Swap.UsedPercent
	}
	if d.Load != nil {
		h.load1, h.load5, h.load15 = &d.Load.Load1, &d.Load.Load5, &d.Load.Load15
	}
	if u := d.NetworkUplinks; u != nil {
		if u.SendRate != nil && u.RecvRate != nil {
			h.send, h.recv = u.SendRate, u.RecvRate
		} else {
			// The v0.1.0 public reader accepted only JSON numbers for single
			// directions. ProtoJSON represents non-finite values as strings.
			if u.SendRate != nil && finiteMeasurement(*u.SendRate) {
				h.partialSend = u.SendRate
			}
			if u.RecvRate != nil && finiteMeasurement(*u.RecvRate) {
				h.partialRecv = u.RecvRate
			}
		}
	}
	for _, v := range []*float64{h.swap, h.load1, h.load5, h.load15, h.send, h.recv} {
		if v != nil && !finiteMeasurement(*v) {
			return h, errors.New("无效扩展指标")
		}
	}
	return h, nil
}

func finiteMeasurement(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// SaveMetrics 追加一条指标快照，同时把 last_seen_at 推到当前时间——
// 能发指标就说明 Agent 活着，两个事实放在同一事务里保持一致。
func (s *Store) SaveMetrics(ctx context.Context, agentID string, m Metric) error {
	for _, v := range []float64{m.CPUUsage, m.MemoryUsage, m.DiskUsage} {
		if !finiteMeasurement(v) || v < 0 || v > 100 {
			return errors.New("指标百分比无效")
		}
	}
	sample, err := sampleFromDetails(m.Details)
	if err != nil {
		return err
	}
	var extra any
	if m.Details != nil {
		details, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(m.Details)
		if err != nil {
			return err
		}
		extra = string(details)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始事务失败: %w", err)
	}
	defer tx.Rollback()
	// Serialize ingestion with permanent identity retirement. A queued sample
	// may commit before retirement, but cannot update history/latest afterwards.
	var host idgen.ID
	if err := tx.QueryRowContext(ctx, `SELECT host_id FROM agents WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, agentID).Scan(&host); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE agents SET last_seen_at = clock_timestamp(), updated_at = clock_timestamp() WHERE id = $1`, agentID); err != nil {
		return fmt.Errorf("更新 last_seen_at 失败: %w", err)
	}
	var at time.Time
	var disk monitorDisk
	var reported sql.NullInt64
	var stored []byte
	err = tx.QueryRowContext(ctx, `SELECT network_reported_at, network_counter_baseline FROM agent_metric_latest WHERE agent_id=$1`, agentID).Scan(&reported, &stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var network networkState
	if len(stored) > 0 {
		// The embedded fields preserve the existing JSON baseline format.
		network.networkBaseline = &networkBaseline{}
		if err := json.Unmarshal(stored, &network); err != nil {
			return err
		}
		if network.At.IsZero() {
			network.networkBaseline = nil
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
		return err
	}
	delta, accepted := network.observe(host, m, at, reported.Int64)
	var storedBaseline, reportedAt, from, sent, received any
	if network.Last != nil || network.networkBaseline != nil {
		raw, err := json.Marshal(network)
		if err != nil {
			return err
		}
		storedBaseline = string(raw)
	}
	if accepted {
		reportedAt = m.ReportUnix
	}
	if delta != nil {
		from, sent, received = delta.From, strconv.FormatUint(delta.Sent, 10), strconv.FormatUint(delta.Received, 10)
	}
	err = tx.QueryRowContext(ctx, `WITH latest AS (
		INSERT INTO agent_metric_latest(agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds,details,network_reported_at,network_counter_baseline)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (agent_id) DO UPDATE SET sampled_at=EXCLUDED.sampled_at, cpu_usage=EXCLUDED.cpu_usage,
			memory_usage=EXCLUDED.memory_usage, disk_usage=EXCLUDED.disk_usage,
			uptime_seconds=EXCLUDED.uptime_seconds, details=EXCLUDED.details,
			network_reported_at=coalesce(EXCLUDED.network_reported_at,agent_metric_latest.network_reported_at),
			network_counter_baseline=EXCLUDED.network_counter_baseline
		RETURNING sampled_at,details
	)
	SELECT sampled_at,d.percent,coalesce(d.used_bytes::text,''),coalesce(d.total_bytes::text,'')
	FROM latest CROSS JOIN LATERAL monitor_mount_usage(latest.details) d`,
		agentID, at, m.CPUUsage, m.MemoryUsage, m.DiskUsage, m.UptimeSecs, extra, reportedAt, storedBaseline,
	).Scan(&at, &disk.percent, &disk.capacity.Used, &disk.capacity.Total)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_metric_samples (
	id, agent_id, sampled_at, cpu_usage, memory_usage, disk_usage, disk_mount,
	swap, load1, load5, load15, connections, processes,
	net_uplink_send, net_uplink_recv, partial_send, partial_recv, net_sent_bytes, net_received_bytes, net_interval_start
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18::text::numeric,$19::text::numeric,$20)`,
		s.ids.NewID(), agentID, at, m.CPUUsage, m.MemoryUsage, m.DiskUsage, disk.percent,
		sample.swap, sample.load1, sample.load5, sample.load15, sample.connections, sample.processes,
		sample.send, sample.recv, sample.partialSend, sample.partialRecv, sent, received, from); err != nil {
		return fmt.Errorf("写入指标失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.observeMetric(agentID, at, disk, m)
	return nil
}

// HostView 是主机列表行：资产 + 当前 Agent + 最新指标。
// Agent 与指标均可缺省（资产已建、未注册或无采样）。
// host_id 序列化为字符串（雪花 ID 超出 JS 安全整数，见 idgen）。
type HostView struct {
	IconKey                 string      `json:"icon_key,omitempty"`
	SmartEnabled            bool        `json:"smart_enabled"`
	MaintenanceEndsAt       *time.Time  `json:"maintenance_ends_at"`
	HostID                  idgen.ID    `json:"host_id"`
	Name                    string      `json:"name"`
	Address                 string      `json:"address"`
	Description             string      `json:"description"`
	AllowPersonalSpaceMount bool        `json:"allow_personal_space_mount"`
	GroupID                 *idgen.ID   `json:"group_id"`
	SSHCount                int         `json:"ssh_count"`
	CreatedAt               time.Time   `json:"created_at"`
	AgentID                 *string     `json:"agent_id"`
	AgentVersion            *string     `json:"agent_version"`
	AgentOS                 string      `json:"agent_os"`
	LastSeenAt              *time.Time  `json:"last_seen_at"`
	Online                  bool        `json:"online"`
	LatestMetric            *MetricView `json:"latest_metric"`
}

// MetricView 是最新一条指标的快照视图。
// uptime 用 idgen.Long 出网：64 位整数一律字符串（D045）。
type MetricView struct {
	CPUUsage    float64         `json:"cpu_usage"`
	MemoryUsage float64         `json:"memory_usage"`
	DiskUsage   float64         `json:"disk_usage"`
	UptimeSecs  idgen.Long      `json:"uptime_seconds"`
	SampledAt   time.Time       `json:"sampled_at"`
	Details     json.RawMessage `json:"details,omitempty"`
}

// HostIDByAgent 由 Agent 身份反查所属资产，供授权检查使用（D046）。
// Agent 不存在或已吊销返回 sql.ErrNoRows 语义的错误。
func (s *Store) HostIDByAgent(ctx context.Context, agentID string) (idgen.ID, error) {
	var id idgen.ID
	err := s.db.QueryRowContext(ctx,
		"SELECT host_id FROM agents WHERE id = $1 AND revoked_at IS NULL", agentID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("查询 Agent 所属资产失败: %w", err)
	}
	return id, nil
}

// ListHosts 聚合资产列表与每个资产的最新一条指标（LATERAL 取最新）。
// online 在 Go 侧按 last_seen_at 与阈值比较得出，不把「现在」下沉到
// SQL，避免数据库时区与控制端时钟分歧影响判断。
func (s *Store) ListHosts(ctx context.Context, onlineThreshold time.Duration) ([]HostView, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT h.id, h.name, h.created_at, h.address, h.description, h.group_id, h.allow_personal_space_mount, h.smart_enabled, h.icon_key, (SELECT count(*) FROM ssh_connections c WHERE c.host_id=h.id),
       a.id, a.agent_version, COALESCE(a.agent_os, ''), a.last_seen_at,
       m.cpu_usage, m.memory_usage, m.disk_usage, m.uptime_seconds, m.sampled_at, m.details, maintenance.ends_at
  FROM hosts h
  LEFT JOIN LATERAL (SELECT * FROM agents WHERE host_id=h.id AND revoked_at IS NULL ORDER BY created_at DESC,id LIMIT 1) a ON true
  LEFT JOIN agent_metric_latest m ON m.agent_id=a.id
  LEFT JOIN monitor_alert_maintenance maintenance ON maintenance.host_id=h.id AND maintenance.ended_at IS NULL AND maintenance.ends_at>clock_timestamp()
 WHERE h.removed_at IS NULL
 ORDER BY h.id`)
	if err != nil {
		return nil, fmt.Errorf("查询资产列表失败: %w", err)
	}
	defer rows.Close()

	now := time.Now()
	out := []HostView{}
	for rows.Next() {
		var (
			v         HostView
			agentID   sql.NullString
			agentVer  sql.NullString
			lastSeen  sql.NullTime
			cpu       sql.NullFloat64
			mem       sql.NullFloat64
			disk      sql.NullFloat64
			uptime    sql.NullInt64
			sampledAt sql.NullTime
			details   []byte
		)
		if err := rows.Scan(&v.HostID, &v.Name, &v.CreatedAt, &v.Address, &v.Description, &v.GroupID, &v.AllowPersonalSpaceMount, &v.SmartEnabled, &v.IconKey, &v.SSHCount,
			&agentID, &agentVer, &v.AgentOS, &lastSeen,
			&cpu, &mem, &disk, &uptime, &sampledAt, &details, &v.MaintenanceEndsAt); err != nil {
			return nil, fmt.Errorf("扫描资产行失败: %w", err)
		}
		if agentID.Valid {
			v.AgentID = &agentID.String
		}
		if agentVer.Valid {
			v.AgentVersion = &agentVer.String
		}
		if lastSeen.Valid {
			t := lastSeen.Time
			v.LastSeenAt = &t
			v.Online = now.Sub(t) <= onlineThreshold
		}
		if cpu.Valid && mem.Valid && disk.Valid && uptime.Valid && sampledAt.Valid {
			v.LatestMetric = &MetricView{
				CPUUsage:    cpu.Float64,
				MemoryUsage: mem.Float64,
				DiskUsage:   disk.Float64,
				UptimeSecs:  idgen.Long(uptime.Int64),
				SampledAt:   sampledAt.Time,
				Details:     details,
			}
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
