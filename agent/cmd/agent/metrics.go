package main

import (
	"context"
	"errors"
	"log"
	"net"
	"runtime"
	"strings"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
	"google.golang.org/protobuf/proto"
)

type networkSample struct {
	sent uint64
	recv uint64
	at   time.Time
}

type metricsCollector struct {
	system          *agentv1.SystemInfo
	systemAt        time.Time
	previous        map[string]networkSample
	ignorePartition func(path, source string) bool
	dsm             bool
	sampleNetwork   func(*agentv1.HostDetails)
}

// Sampling runs outside the control loop. A slow OS query never blocks PTY,
// heartbeat or cancellation processing, and missed periods are not replayed.
func collectMetrics(ctx context.Context, stop <-chan struct{}, output chan<- *agentv1.HostMetrics, ignorePartition func(path, source string) bool) {
	ticker := time.NewTicker(metricsInterval)
	defer ticker.Stop()
	sampleNetwork, stopNetwork := newNetworkSampler(ctx)
	defer stopNetwork()
	collector := metricsCollector{
		previous:        make(map[string]networkSample),
		ignorePartition: ignorePartition,
		dsm:             isDSMHost("/etc/synoinfo.conf"),
		sampleNetwork:   sampleNetwork,
	}
	for {
		sampleCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		m, err := collector.collect(sampleCtx)
		cancel()
		if err != nil {
			log.Printf("Failed to collect metrics: %v", err)
		} else {
			select {
			case output <- m:
			case <-ctx.Done():
				return
			case <-stop:
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
		}
	}
}

func (c *metricsCollector) collect(ctx context.Context) (*agentv1.HostMetrics, error) {
	details := &agentv1.HostDetails{}
	result := &agentv1.HostMetrics{Details: details}
	unavailable := func(name string) { details.Unavailable = append(details.Unavailable, name) }
	cpuPct, err := cpu.PercentWithContext(ctx, 0, false)
	if err != nil || len(cpuPct) == 0 {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("CPU sample is empty")
	}
	result.CpuUsage = cpuPct[0]
	if cores, err := cpu.PercentWithContext(ctx, 0, true); err == nil && len(cores) > 0 {
		details.CpuCoreUsage = cores
	} else {
		unavailable("cpu_core_usage")
	}
	vm, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return nil, err
	}
	result.MemoryUsage = vm.UsedPercent
	details.Memory = &agentv1.MemoryStats{Total: vm.Total, Used: vm.Used, UsedPercent: vm.UsedPercent, Free: proto.Uint64(vm.Free)}
	// gopsutil exposes Linux page cache (including reclaimable slab). Other
	// platforms do not expose an equivalent value; zero would imply support.
	if runtime.GOOS == "linux" {
		details.Memory.Cached = proto.Uint64(vm.Cached)
	} else {
		unavailable("memory_cached")
	}
	result.DiskUsage, err = c.collectDisks(ctx, details, disk.UsageWithContext)
	if err != nil {
		return nil, err
	}
	uptime, err := host.UptimeWithContext(ctx)
	if err != nil {
		return nil, err
	}
	result.UptimeSeconds = int64(uptime)
	if swap, err := mem.SwapMemoryWithContext(ctx); err == nil {
		details.Swap = &agentv1.MemoryStats{Total: swap.Total, Used: swap.Used, UsedPercent: swap.UsedPercent}
	} else {
		unavailable("swap")
	}
	if average, err := load.AvgWithContext(ctx); err == nil {
		details.Load = &agentv1.LoadStats{Load1: average.Load1, Load5: average.Load5, Load15: average.Load15}
	} else {
		unavailable("load")
	}
	if pids, err := process.PidsWithContext(ctx); err == nil {
		details.ProcessCount = proto.Uint32(uint32(len(pids)))
	} else {
		unavailable("process_count")
	}
	details.TcpConnectionCount = connectionCount(ctx, "tcp")
	if details.TcpConnectionCount == nil {
		unavailable("tcp_connection_count")
	}
	details.UdpConnectionCount = connectionCount(ctx, "udp")
	if details.UdpConnectionCount == nil {
		unavailable("udp_connection_count")
	}
	if c.system == nil || time.Since(c.systemAt) >= 5*time.Minute {
		if info, err := host.InfoWithContext(ctx); err == nil {
			system := &agentv1.SystemInfo{Hostname: info.Hostname, Os: info.OS, Platform: info.Platform, PlatformVersion: info.PlatformVersion, KernelVersion: info.KernelVersion, Architecture: runtime.GOARCH, VirtualizationSystem: info.VirtualizationSystem, VirtualizationRole: info.VirtualizationRole}
			if cpus, err := cpu.InfoWithContext(ctx); err == nil && len(cpus) > 0 {
				system.CpuModel = cpuModelSummary(cpus)
			}
			if count, err := cpu.CountsWithContext(ctx, true); err == nil {
				system.LogicalCpus = uint32(count)
			}
			if count, err := cpu.CountsWithContext(ctx, false); err == nil {
				system.PhysicalCpus = uint32(count)
			}
			c.system = system
			c.systemAt = time.Now()
		} else {
			unavailable("system")
		}
	}
	details.System = c.system
	c.networks(ctx, details)
	return result, nil
}

func diskMountKey(mountpoint string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(strings.TrimRight(mountpoint, "/\\"))
	}
	return mountpoint
}

// CPU records may describe different core types on heterogeneous processors.
// Keep all reported models without treating record count as physical core count.
func cpuModelSummary(cpus []cpu.InfoStat) string {
	models := make([]string, 0)
	seen := make(map[string]bool)
	for _, info := range cpus {
		model := strings.TrimSpace(info.ModelName)
		if model != "" && !seen[model] {
			models = append(models, model)
			seen[model] = true
		}
	}
	return strings.Join(models, " + ")
}

func (c *metricsCollector) networks(ctx context.Context, details *agentv1.HostDetails) {
	if c.sampleNetwork != nil {
		c.sampleNetwork(details)
		return
	}
	c.previous = sampleNetworkCounters(ctx, details, c.previous, nil)
}

func sampleNetworkCounters(ctx context.Context, details *agentv1.HostDetails, previous map[string]networkSample, roles map[string]agentv1.NetworkRole) map[string]networkSample {
	counters, err := gnet.IOCountersWithContext(ctx, true)
	if err != nil {
		details.Unavailable = append(details.Unavailable, "networks")
		return previous
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		details.Unavailable = append(details.Unavailable, "network_addresses")
	}
	byName := make(map[string]net.Interface, len(interfaces))
	for _, item := range interfaces {
		byName[item.Name] = item
	}
	now := time.Now()
	next := make(map[string]networkSample, len(counters))
	var totals networkTotals
	for _, counter := range counters {
		if roles != nil {
			if _, seen := next[counter.Name]; seen {
				continue
			}
		} else if len(details.Networks) >= 128 {
			break
		}
		item := &agentv1.NetworkStats{Name: counter.Name, BytesSent: counter.BytesSent, BytesRecv: counter.BytesRecv, PacketsSent: counter.PacketsSent, PacketsRecv: counter.PacketsRecv, Role: agentv1.NetworkRole_NETWORK_ROLE_UNKNOWN}
		if role, found := roles[counter.Name]; found {
			item.Role = role
		}
		if iface, ok := byName[counter.Name]; ok {
			item.Loopback = iface.Flags&net.FlagLoopback != 0
			if item.Loopback {
				item.Role = agentv1.NetworkRole_NETWORK_ROLE_INTERNAL
			}
			if addresses, err := iface.Addrs(); err == nil {
				for _, address := range addresses {
					item.Addresses = append(item.Addresses, address.String())
				}
			}
		}
		if prior, ok := previous[counter.Name]; ok {
			send, recv, valid := networkRates(prior, networkSample{counter.BytesSent, counter.BytesRecv, now})
			if valid {
				item.SendRate = &send
				item.RecvRate = &recv
			}
		}
		next[counter.Name] = networkSample{counter.BytesSent, counter.BytesRecv, now}
		details.Networks = append(details.Networks, item)
		totals.add(item, true)
	}
	if roles != nil {
		for name, role := range roles {
			if _, seen := next[name]; !seen && role == uplinkRole {
				totals.add(&agentv1.NetworkStats{Role: role}, false)
			}
		}
		totals.publish(details)
	}
	return next
}

func networkRates(previous, next networkSample) (float64, float64, bool) {
	seconds := next.at.Sub(previous.at).Seconds()
	if seconds <= 0 || next.sent < previous.sent || next.recv < previous.recv {
		return 0, 0, false
	}
	return float64(next.sent-previous.sent) / seconds, float64(next.recv-previous.recv) / seconds, true
}
