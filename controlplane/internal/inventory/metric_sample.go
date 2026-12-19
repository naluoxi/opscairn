package inventory

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// PendingSample is the numeric projection shared by history, traffic and
// alerts. Values are immutable after acceptance. Never retain a whole Agent
// message per point, or expose this internal record as an API response.
type PendingSample struct {
	HostID      idgen.ID   `json:"host_id"`
	ID          idgen.ID   `json:"id"`
	AgentID     string     `json:"agent_id"`
	SampledAt   time.Time  `json:"sampled_at"`
	CPU         float64    `json:"cpu_usage"`
	Memory      float64    `json:"memory_usage"`
	Disk        float64    `json:"disk_usage"`
	Mount       *float64   `json:"disk_mount"`
	Swap        *float64   `json:"swap"`
	Load1       *float64   `json:"load1"`
	Load5       *float64   `json:"load5"`
	Load15      *float64   `json:"load15"`
	Connections *uint32    `json:"connections"`
	TCP         *uint32    `json:"tcp_connections"`
	UDP         *uint32    `json:"udp_connections"`
	Processes   *uint32    `json:"processes"`
	Send        *float64   `json:"net_uplink_send"`
	Recv        *float64   `json:"net_uplink_recv"`
	PartialSend *float64   `json:"partial_send"`
	PartialRecv *float64   `json:"partial_recv"`
	Sent        *uint64    `json:"net_sent_bytes"`
	Received    *uint64    `json:"net_received_bytes"`
	From        *time.Time `json:"net_interval_start"`
}

type metricSnapshot struct {
	MetricView
	disk monitorDisk
	metricCheckpoint
}

type metricCheckpoint struct {
	network  networkState
	reported int64
	at       time.Time
}

func (c metricCheckpoint) size() int {
	n := 256
	if c.network.networkBaseline != nil {
		for name, counter := range c.network.Links {
			n += 192 + len(name) + len(counter.Master)
		}
	}
	return n
}

// Match monitor_mount_usage, including missing used=0, zero capacity,
// invalid disks and sums beyond the range of an individual uint64.
func mountUsage(details *agentv1.HostDetails) monitorDisk {
	var total, used, n big.Int
	for _, d := range details.GetDisks() {
		if d.GetTotal() == 0 || d.GetUsed() > d.GetTotal() {
			continue
		}
		total.Add(&total, n.SetUint64(d.Total))
		used.Add(&used, n.SetUint64(d.Used))
	}
	if total.Sign() == 0 {
		return monitorDisk{}
	}
	n.Mul(&used, big.NewInt(100))
	percent, _ := new(big.Rat).SetFrac(&n, &total).Float64()
	return monitorDisk{percent: &percent, capacity: monitorCapacity{Used: used.String(), Total: total.String()}}
}

func copyValue[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func prepareSample(agent string, host idgen.ID, m Metric, at time.Time) (PendingSample, *metricSnapshot, error) {
	var row PendingSample
	for _, v := range []float64{m.CPUUsage, m.MemoryUsage, m.DiskUsage} {
		if !finiteMeasurement(v) || v < 0 || v > 100 {
			return row, nil, errors.New("指标百分比无效")
		}
	}
	h, err := sampleFromDetails(m.Details)
	if err != nil {
		return row, nil, err
	}
	snapshot := &metricSnapshot{
		MetricView: MetricView{
			CPUUsage: m.CPUUsage, MemoryUsage: m.MemoryUsage, DiskUsage: m.DiskUsage,
			UptimeSecs: idgen.Long(m.UptimeSecs), SampledAt: at,
		},
		disk: mountUsage(m.Details),
	}
	if m.Details != nil {
		snapshot.Details, err = (protojson.MarshalOptions{UseProtoNames: true}).Marshal(m.Details)
		if err != nil {
			return row, nil, err
		}
		if containsJSONNull(snapshot.Details) {
			return row, nil, errors.New("metric details contain NUL")
		}
		row.TCP, row.UDP = copyValue(m.Details.TcpConnectionCount), copyValue(m.Details.UdpConnectionCount)
	}
	row.AgentID, row.HostID, row.SampledAt = agent, host, at
	row.CPU, row.Memory, row.Disk, row.Mount = m.CPUUsage, m.MemoryUsage, m.DiskUsage, snapshot.disk.percent
	row.Swap, row.Load1, row.Load5, row.Load15 = copyValue(h.swap), copyValue(h.load1), copyValue(h.load5), copyValue(h.load15)
	row.Connections, row.Processes = copyValue(h.connections), copyValue(h.processes)
	row.Send, row.Recv, row.PartialSend, row.PartialRecv = copyValue(h.send), copyValue(h.recv), copyValue(h.partialSend), copyValue(h.partialRecv)
	return row, snapshot, nil
}

// PostgreSQL jsonb cannot represent U+0000. A quoted backslash followed
// by the literal text u0000 is valid and must survive.
func containsJSONNull(data []byte) bool {
	for {
		i := bytes.Index(data, []byte(`\u0000`))
		if i < 0 {
			return false
		}
		slashes := 0
		for j := i - 1; j >= 0 && data[j] == '\\'; j-- {
			slashes++
		}
		if slashes%2 == 0 {
			return true
		}
		data = data[i+6:]
	}
}

func (s *metricSnapshot) advance(previous metricCheckpoint, row *PendingSample, m Metric) {
	s.metricCheckpoint = previous
	s.at = row.SampledAt
	delta, accepted := s.network.observe(row.HostID, m, row.SampledAt, s.reported)
	if accepted {
		s.reported = m.ReportUnix
	}
	if delta != nil {
		row.From, row.Sent, row.Received = &delta.From, &delta.Sent, &delta.Received
	}
}

type metricQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readBaseline(ctx context.Context, q metricQuery, agent string, host idgen.ID) (metricCheckpoint, error) {
	var stored []byte
	var sampled sql.NullTime
	var s metricCheckpoint
	err := q.QueryRowContext(ctx, `SELECT coalesce(m.network_reported_at,0),m.network_counter_baseline,m.sampled_at
        FROM agents a LEFT JOIN agent_metric_latest m ON m.agent_id=a.id
        WHERE a.id=$1 AND a.host_id=$2 AND a.revoked_at IS NULL`, agent, host).Scan(&s.reported, &stored, &sampled)
	s.at = sampled.Time
	if err != nil {
		return metricCheckpoint{}, err
	}
	if len(stored) > 0 {
		s.network.networkBaseline = &networkBaseline{}
		if err := json.Unmarshal(stored, &s.network); err != nil {
			return metricCheckpoint{}, err
		}
		if s.network.At.IsZero() {
			s.network.networkBaseline = nil
		}
	}
	return s, nil
}
