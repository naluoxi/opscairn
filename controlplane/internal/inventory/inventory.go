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
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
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
	metrics   metricBuffer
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

// HostView 是主机列表行：资产 + 当前 Agent + 最新指标。
// Agent 与指标均可缺省（资产已建、未注册或无采样）。
// host_id 序列化为字符串（雪花 ID 超出 JS 安全整数，见 idgen）。
type HostView struct {
	AccessNumber            int64       `json:"-"`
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
	recent := s.recentMetrics()
	rows, err := s.db.QueryContext(ctx, `
SELECT h.id, h.access_number, h.name, h.created_at, h.address, h.description, h.group_id, h.allow_personal_space_mount, h.smart_enabled, h.icon_key, (SELECT count(*) FROM ssh_connections c WHERE c.host_id=h.id),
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
		if err := rows.Scan(&v.HostID, &v.AccessNumber, &v.Name, &v.CreatedAt, &v.Address, &v.Description, &v.GroupID, &v.AllowPersonalSpaceMount, &v.SmartEnabled, &v.IconKey, &v.SSHCount,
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
		if live, ok := recent[agentID.String]; ok && live.host == v.HostID {
			if v.LastSeenAt == nil || live.seen.After(*v.LastSeenAt) {
				v.LastSeenAt = &live.seen
				v.Online = now.Sub(live.seen) <= onlineThreshold
			}
			if live.latest != nil && (v.LatestMetric == nil || !live.latest.SampledAt.Before(v.LatestMetric.SampledAt)) {
				details, err := live.latest.details.json()
				if err != nil {
					return nil, err
				}
				snapshot := live.latest.MetricView
				snapshot.Details = append(json.RawMessage(nil), details...)
				v.LatestMetric = &snapshot
			}
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
