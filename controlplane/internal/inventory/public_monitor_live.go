package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"math"
	"math/big"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// One immutable publication per Panel. Visitors only load this pointer; even
// JSON encoding and totals are shared. The working entries are writer-only.
type monitorPublication struct {
	session  context.Context
	overview []byte
	details  map[string][]byte
}

type monitorEntry struct {
	PublicNode
	facts    monitorDetailFacts
	agent    string
	lastSeen time.Time
	hostIcon string
	system   string
}

type liveMonitor struct {
	mu         sync.Mutex
	session    context.Context
	queueMu    sync.Mutex
	queued     map[string]monitorUpdate
	view       atomic.Pointer[monitorPublication]
	threshold  time.Duration
	wallpapers map[string]string
	enabled    bool
	ordered    []*monitorEntry
	byAgent    map[string]*monitorEntry
	timer      *time.Timer
	deadline   time.Time
}

// Load the publication on startup and after reacquiring Panel ownership.
func (s *Store) StartPublicMonitor(ctx context.Context, threshold time.Duration) error {
	live := &s.live
	live.mu.Lock()
	defer live.mu.Unlock()
	live.reset()
	live.session = s.MetricSession()
	if live.session == nil {
		return context.Canceled
	}
	live.threshold = threshold
	recent := s.recentMetrics()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := live.load(ctx, tx); err != nil {
		live.reset()
		return err
	}
	live.overlay(recent)
	live.publish()
	return nil
}

func (s *Store) StopPublicMonitor() {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	s.live.reset()
}

// Structural changes are rare. Refresh the published membership synchronously
// after a bind, retirement, asset removal or preset icon change.
func (s *Store) MonitorInventoryChanged() {
	m := &s.live
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.enabled {
		return
	}
	m.view.Store(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recent := s.recentMetrics()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err == nil {
		defer tx.Rollback()
		next := new(liveMonitor)
		err = next.load(ctx, tx)
		if err == nil {
			m.install(next)
			m.overlay(recent)
			m.publish()
			return
		}
	}
	// Keep the projection closed until the next successful refresh.
	m.byAgent = nil
	m.ordered = nil
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.deadline = time.Time{}
	log.Printf("[public-monitor] membership refresh failed: %v", err)
}

func (m *liveMonitor) install(next *liveMonitor) {
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.deadline = time.Time{}
	m.enabled, m.wallpapers = next.enabled, next.wallpapers
	m.ordered, m.byAgent = next.ordered, next.byAgent
	if !m.enabled {
		m.view.Store(nil)
	}
}

func (m *liveMonitor) reset() {
	m.view.Store(nil)
	m.enabled = false
	m.ordered = nil
	m.byAgent = nil
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.deadline = time.Time{}
}

func (m *liveMonitor) load(ctx context.Context, tx *sql.Tx) error {
	m.reset()
	if err := tx.QueryRowContext(ctx, "SELECT enabled FROM public_monitor_settings WHERE singleton").Scan(&m.enabled); err != nil || !m.enabled {
		return err
	}
	var err error
	m.wallpapers, err = readMonitorWallpapers(ctx, tx)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT n.public_key,n.public_name,h.icon_key,coalesce(a.id,''),
		coalesce(a.agent_os,''),coalesce(m.details->'system'->>'platform',''),coalesce(m.details->'system'->>'os',''),a.last_seen_at,m.sampled_at,
		m.uptime_seconds,m.cpu_usage,m.memory_usage,d.percent,coalesce(d.used_bytes::text,''),coalesce(d.total_bytes::text,''),
		coalesce(m.details->'memory'->>'used','0'),coalesce(m.details->'memory'->>'total','0'),m.details->'load',
		CASE WHEN jsonb_typeof(net)='object' THEN coalesce(net->>'bytes_sent','0') END,
		CASE WHEN jsonb_typeof(net)='object' THEN coalesce(net->>'bytes_recv','0') END,
		(net->>'send_rate')::double precision,(net->>'recv_rate')::double precision`+monitorSources+`
		LEFT JOIN agent_metric_latest m ON m.agent_id=a.id
		CROSS JOIN LATERAL monitor_mount_usage(m.details) d
		LEFT JOIN LATERAL (SELECT m.details->'network_uplinks' AS net) uplink ON true
		WHERE `+monitorEligible+` ORDER BY n.position`)
	if err != nil {
		return err
	}
	defer rows.Close()
	m.byAgent = make(map[string]*monitorEntry)
	for rows.Next() {
		entry := new(monitorEntry)
		var seen *time.Time
		var platform, reportedOS string
		var disk monitorDisk
		var memoryUsed, memoryTotal string
		var rawLoad []byte
		err = rows.Scan(&entry.Key, &entry.Name, &entry.hostIcon, &entry.agent, &entry.system, &platform, &reportedOS, &seen,
			&entry.ReportedAt, &entry.Uptime, &entry.CPU, &entry.Memory, &disk.percent, &disk.capacity.Used, &disk.capacity.Total,
			&memoryUsed, &memoryTotal, &rawLoad, &entry.Sent, &entry.Received, &entry.SendRate, &entry.ReceiveRate)
		if err != nil {
			return err
		}
		if entry.ReportedAt != nil {
			*entry.ReportedAt = entry.ReportedAt.UTC()
		}
		entry.setDisk(disk)
		used, usedErr := strconv.ParseUint(memoryUsed, 10, 64)
		total, totalErr := strconv.ParseUint(memoryTotal, 10, 64)
		if usedErr == nil && totalErr == nil {
			entry.facts.MemoryCapacity = monitorMemory(used, total)
		}
		var load *agentv1.LoadStats
		if len(rawLoad) > 0 && json.Unmarshal(rawLoad, &load) == nil {
			entry.facts.Load = monitorLoad(load)
		}
		entry.facts.System = monitorSystem(reportedOS, entry.system)
		if seen != nil {
			entry.lastSeen = *seen
		}
		entry.Icon = monitorIcon(entry.hostIcon, platform, entry.system)
		m.ordered = append(m.ordered, entry)
		if entry.agent != "" {
			m.byAgent[entry.agent] = entry
		}
	}
	return rows.Err()
}

type monitorDisk struct {
	percent  *float64
	capacity monitorCapacity
}

func (e *monitorEntry) setDisk(disk monitorDisk) {
	e.Disk = disk.percent
	e.facts.DiskCapacity = nil
	if disk.percent != nil {
		e.facts.DiskCapacity = &disk.capacity
	}
}

func monitorSystem(reported, registered string) string {
	for _, os := range [2]string{reported, registered} {
		switch os {
		case "linux":
			return "Linux"
		case "darwin":
			return "macOS"
		case "windows":
			return "Windows"
		case "freebsd":
			return "FreeBSD"
		}
	}
	return ""
}

func monitorMemory(used, total uint64) *monitorCapacity {
	if total == 0 || used > total {
		return nil
	}
	return &monitorCapacity{Used: strconv.FormatUint(used, 10), Total: strconv.FormatUint(total, 10)}
}

func monitorLoad(load *agentv1.LoadStats) *[3]float64 {
	if load == nil {
		return nil
	}
	values := [3]float64{load.Load1, load.Load5, load.Load15}
	for _, value := range values {
		if value < 0 || math.IsInf(value, 0) || math.IsNaN(value) {
			return nil
		}
	}
	return &values
}

func monitorIcon(preset, platform, system string) string {
	if preset != "" {
		return preset
	}
	switch platform {
	case "debian", "ubuntu", "fedora", "proxmox", "dsm", "alpine-linux":
		return platform
	}
	switch system {
	case "windows", "linux":
		return system
	case "darwin":
		return "macos"
	default:
		return ""
	}
}

type trafficTotals struct {
	Online      int      `json:"online"`
	Sent        *string  `json:"bytes_sent,omitempty"`
	Received    *string  `json:"bytes_recv,omitempty"`
	SendRate    *float64 `json:"send_rate,omitempty"`
	ReceiveRate *float64 `json:"recv_rate,omitempty"`
}

func addBytes(sum **big.Int, value *string) {
	if value == nil {
		return
	}
	n, ok := new(big.Int).SetString(*value, 10)
	if !ok || n.Sign() < 0 {
		return
	}
	if *sum == nil {
		*sum = n
	} else {
		(*sum).Add(*sum, n)
	}
}

func sumRate(sum **float64, value *float64) {
	if value == nil {
		return
	}
	if *sum == nil {
		*sum = new(float64)
	}
	**sum += *value
}

func validRate(value *float64) *float64 {
	if value == nil || *value < 0 || math.IsInf(*value, 0) || math.IsNaN(*value) {
		return nil
	}
	return value
}

func (m *liveMonitor) publish() {
	if !m.enabled {
		return
	}
	now := time.Now()
	board := struct {
		Wallpapers map[string]string `json:"wallpapers"`
		Nodes      []PublicNode      `json:"nodes"`
		Totals     trafficTotals     `json:"totals"`
	}{Wallpapers: m.wallpapers, Nodes: make([]PublicNode, 0, len(m.ordered))}
	view := &monitorPublication{session: m.session, details: make(map[string][]byte, len(m.ordered))}
	var sent, received *big.Int
	var next time.Time
	var offline []PublicNode
	for _, entry := range m.ordered {
		node := entry.PublicNode
		expiry := entry.lastSeen.Add(m.threshold)
		node.Online = expiry.After(now)
		if node.Online {
			board.Totals.Online++
			if next.IsZero() || expiry.Before(next) {
				next = expiry
			}
		}
		node.SendRate, node.ReceiveRate = validRate(node.SendRate), validRate(node.ReceiveRate)
		if !node.Online || node.ReportedAt == nil || !node.ReportedAt.Add(m.threshold).After(now) {
			node.SendRate, node.ReceiveRate = nil, nil
		} else if deadline := node.ReportedAt.Add(m.threshold); deadline.Before(next) {
			next = deadline
		}
		addBytes(&sent, node.Sent)
		addBytes(&received, node.Received)
		sumRate(&board.Totals.SendRate, node.SendRate)
		sumRate(&board.Totals.ReceiveRate, node.ReceiveRate)
		if node.Online {
			board.Nodes = append(board.Nodes, node)
		} else {
			offline = append(offline, node)
		}
		data, err := json.Marshal(struct {
			Wallpapers map[string]string `json:"wallpapers"`
			Node       monitorNodeDetail `json:"node"`
		}{m.wallpapers, monitorNodeDetail{node, entry.facts}})
		if err != nil {
			m.view.Store(nil)
			return
		}
		view.details[node.Key] = data
	}
	if sent != nil {
		v := sent.String()
		board.Totals.Sent = &v
	}
	if received != nil {
		v := received.String()
		board.Totals.Received = &v
	}
	board.Nodes = append(board.Nodes, offline...)
	var err error
	view.overview, err = json.Marshal(board)
	if err != nil {
		m.view.Store(nil)
		return
	}
	m.view.Store(view)
	if !next.IsZero() {
		m.schedule(next)
	}
}

// Coalesce bursts of accepted samples. Expiration has its own deadline even
// if all Agents disappear and there are no visitors or further writes.
func (m *liveMonitor) schedule(at time.Time) {
	if m.timer != nil {
		if !at.Before(m.deadline) {
			return
		}
		m.timer.Stop()
	}
	m.deadline = at
	m.timer = time.AfterFunc(time.Until(at), func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if !m.deadline.Equal(at) {
			return
		}
		m.timer = nil
		m.deadline = time.Time{}
		m.publish()
	})
}

func (s *Store) PublicMonitorJSON(key string) ([]byte, bool) {
	view := s.live.view.Load()
	if view == nil {
		return nil, false
	}
	if s.metrics.session != nil && (view.session == nil || view.session != s.MetricSession() || view.session.Err() != nil) {
		return nil, false
	}
	if key == "" {
		return view.overview, true
	}
	data, ok := view.details[key]
	return data, ok
}

func (s *Store) MonitorSeen(agent string, at time.Time) {
	s.observeAccepted(agent, at, nil, Metric{})
}

func (m *liveMonitor) seen(agent string, at time.Time) {
	if entry := m.byAgent[agent]; entry != nil && at.After(entry.lastSeen) {
		wasOffline := !entry.lastSeen.Add(m.threshold).After(at)
		entry.lastSeen = at
		if wasOffline {
			m.schedule(time.Now())
		}
	}
}

func (s *Store) observeMetric(agent string, at time.Time, disk monitorDisk, sample Metric) {
	m := &s.live
	m.mu.Lock()
	defer m.mu.Unlock()
	m.apply(agent, at, disk, sample)
}

func (m *liveMonitor) apply(agent string, at time.Time, disk monitorDisk, sample Metric) {
	entry := m.byAgent[agent]
	if entry == nil || (entry.ReportedAt != nil && at.Before(*entry.ReportedAt)) {
		return
	}
	if at.After(entry.lastSeen) {
		entry.lastSeen = at
	}
	uptime := idgen.Long(sample.UptimeSecs)
	entry.ReportedAt, entry.Uptime = &at, &uptime
	// Keep the public view independent of the private host details in sample.
	cpu, memoryUsage := sample.CPUUsage, sample.MemoryUsage
	entry.CPU, entry.Memory = &cpu, &memoryUsage
	entry.setDisk(disk)
	memory := sample.Details.GetMemory()
	entry.facts.MemoryCapacity = monitorMemory(memory.GetUsed(), memory.GetTotal())
	entry.facts.Load = monitorLoad(sample.Details.GetLoad())
	system := sample.Details.GetSystem()
	entry.facts.System = monitorSystem(system.GetOs(), entry.system)
	entry.Icon = monitorIcon(entry.hostIcon, system.GetPlatform(), entry.system)
	entry.Sent, entry.Received, entry.SendRate, entry.ReceiveRate = nil, nil, nil, nil
	if net := sample.Details.GetNetworkUplinks(); net != nil {
		sent, recv := strconv.FormatUint(net.BytesSent, 10), strconv.FormatUint(net.BytesRecv, 10)
		entry.Sent, entry.Received = &sent, &recv
		entry.SendRate, entry.ReceiveRate = net.SendRate, net.RecvRate
	}
	if m.enabled {
		m.schedule(time.Now().Add(time.Second))
	}
}

type monitorUpdate struct {
	seen, at time.Time
	disk     monitorDisk
	sample   Metric
}

// A reload can hold live.mu across SQL. Keep only the latest public fields
// per Agent until it finishes, independent of the minute queue's lifetime.
func (s *Store) observeAccepted(agent string, at time.Time, snapshot *metricSnapshot, m Metric) {
	live := &s.live
	if live.mu.TryLock() {
		defer live.mu.Unlock()
		if snapshot == nil {
			live.seen(agent, at)
		} else {
			live.apply(agent, at, snapshot.disk, m)
		}
		return
	}
	live.queueMu.Lock()
	defer live.queueMu.Unlock()
	if live.queued == nil {
		live.queued = make(map[string]monitorUpdate)
		go live.replay()
	}
	v := live.queued[agent]
	if at.After(v.seen) {
		v.seen = at
	}
	if snapshot != nil && !at.Before(v.at) {
		system := m.Details.GetSystem()
		v.at, v.disk = at, snapshot.disk
		v.sample = Metric{CPUUsage: m.CPUUsage, MemoryUsage: m.MemoryUsage, UptimeSecs: m.UptimeSecs,
			Details: &agentv1.HostDetails{
				System: &agentv1.SystemInfo{Os: system.GetOs(), Platform: system.GetPlatform()},
				Memory: m.Details.GetMemory(), Load: m.Details.GetLoad(), NetworkUplinks: m.Details.GetNetworkUplinks(),
			},
		}
	}
	live.queued[agent] = v
}

func (m *liveMonitor) replay() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queueMu.Lock()
	updates := m.queued
	m.queued = nil
	m.queueMu.Unlock()
	for agent, v := range updates {
		m.seen(agent, v.seen)
		if !v.at.IsZero() {
			m.apply(agent, v.at, v.disk, v.sample)
		}
	}
}

// Capture recent values before opening the SQL snapshot. A concurrent flush
// can then release its minute without waiting for the membership transaction.
func (live *liveMonitor) overlay(recent map[string]recentMetric) {
	if !live.enabled || len(live.byAgent) == 0 {
		return
	}
	for agent, v := range recent {
		entry := live.byAgent[agent]
		if entry == nil {
			continue
		}
		live.seen(agent, v.seen)
		p := v.latest
		if p == nil {
			continue
		}
		m := Metric{CPUUsage: p.CPUUsage, MemoryUsage: p.MemoryUsage, UptimeSecs: int64(p.UptimeSecs)}
		if len(p.Details) > 0 {
			m.Details = new(agentv1.HostDetails)
			if err := protojson.Unmarshal(p.Details, m.Details); err != nil {
				continue
			}
		}
		live.apply(agent, p.SampledAt, p.disk, m)
	}
}
