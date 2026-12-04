package sshaccess

import (
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// Status is transient and is never saved in Agent metrics/history.
type Status struct {
	Source       string          `json:"source"`
	ConnectionID idgen.ID        `json:"connection_id"`
	SampledAt    time.Time       `json:"sampled_at"`
	CPUUsage     *float64        `json:"cpu_usage,omitempty"`
	Uptime       *idgen.Long     `json:"uptime_seconds,omitempty"`
	Details      json.RawMessage `json:"details"`
}

type cpuCounter struct{ total, idle uint64 }
type networkCounter struct{ recv, sent uint64 }
type linuxSample struct {
	details  *agentv1.HostDetails
	cpus     map[string]cpuCounter
	networks map[string]networkCounter
	uptime   float64
	boot     string
}

func number(s string) (uint64, bool) {
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}
func finite(s string) (float64, bool) {
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0
}

func parseLinuxSample(raw string) (*linuxSample, error) {
	sections := map[string][]string{}
	section := ""
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "@opscairn:") {
			section = strings.TrimPrefix(line, "@opscairn:")
		} else if line != "" {
			sections[section] = append(sections[section], line)
		}
	}
	if section != "end" || len(sections["system"]) != 3 {
		return nil, errors.New("SSH 状态输出不完整或系统不受支持")
	}
	sys := sections["system"]
	sample := &linuxSample{
		details: &agentv1.HostDetails{System: &agentv1.SystemInfo{Os: "linux", Hostname: sys[0], KernelVersion: sys[1], Architecture: sys[2]}},
		cpus:    map[string]cpuCounter{}, networks: map[string]networkCounter{}, uptime: -1,
	}
	d := sample.details
	for _, line := range sections["os"] {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, "\"'")
		switch k {
		case "PRETTY_NAME":
			d.System.Platform = v
		case "VERSION_ID":
			d.System.PlatformVersion = v
		}
	}
	models := []string{}
	for _, line := range sections["cpuinfo"] {
		k, v, ok := strings.Cut(line, ":")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if ok && (k == "model name" || k == "Processor") && v != "" {
			found := false
			for _, model := range models {
				if model == v {
					found = true
				}
			}
			if !found {
				models = append(models, v)
			}
		}
	}
	d.System.CpuModel = strings.Join(models, " + ")
	for _, line := range sections["stat"] {
		f := strings.Fields(line)
		if len(f) < 5 || (f[0] != "cpu" && !strings.HasPrefix(f[0], "cpu")) {
			continue
		}
		if f[0] != "cpu" {
			if _, ok := number(strings.TrimPrefix(f[0], "cpu")); !ok {
				continue
			}
		}
		var c cpuCounter
		valid := true
		// guest/guest_nice are already included in user/nice.
		for i := 1; i < len(f) && i <= 8; i++ {
			v, ok := number(f[i])
			if !ok || math.MaxUint64-c.total < v {
				valid = false
				break
			}
			c.total += v
			if i == 4 || i == 5 {
				c.idle += v
			}
		}
		if valid {
			sample.cpus[f[0]] = c
		}
	}
	d.System.LogicalCpus = uint32(len(sample.cpus))
	if _, ok := sample.cpus["cpu"]; ok {
		d.System.LogicalCpus--
	}
	if len(sample.cpus) == 0 {
		d.Unavailable = append(d.Unavailable, "cpu")
	}
	if f := strings.Fields(strings.Join(sections["uptime"], " ")); len(f) > 0 {
		if v, ok := finite(f[0]); ok && v < float64(math.MaxInt64) {
			sample.uptime = v
		}
	}
	if sample.uptime < 0 {
		d.Unavailable = append(d.Unavailable, "uptime")
	}
	sample.boot = strings.TrimSpace(strings.Join(sections["boot"], ""))
	mem := map[string]uint64{}
	for _, line := range sections["mem"] {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "kB" {
			continue
		}
		if v, ok := number(f[1]); ok && v <= math.MaxUint64/1024 {
			mem[strings.TrimSuffix(f[0], ":")] = v * 1024
		}
	}
	if total, ok := mem["MemTotal"]; ok && total > 0 {
		d.Memory = &agentv1.MemoryStats{Total: total}
		if free, ok := mem["MemFree"]; ok && free <= total {
			d.Memory.Free = &free
		}
		cached, cok := mem["Cached"]
		reclaim, rok := mem["SReclaimable"]
		if cok && rok && cached <= total && reclaim <= total-cached {
			cached += reclaim
			d.Memory.Cached = &cached
		}
		if available, ok := mem["MemAvailable"]; ok && available <= total {
			d.Memory.Used = total - available
			d.Memory.UsedPercent = float64(total-available) / float64(total) * 100
		}
	} else {
		d.Unavailable = append(d.Unavailable, "memory")
	}
	if d.Memory != nil {
		availableBytes, available := mem["MemAvailable"]
		available = available && availableBytes <= d.Memory.Total
		partition := d.Memory.Free != nil && d.Memory.Cached != nil && *d.Memory.Free <= d.Memory.Total-*d.Memory.Cached
		if partition {
			d.Memory.Used = d.Memory.Total - *d.Memory.Free - *d.Memory.Cached
			d.Memory.UsedPercent = float64(d.Memory.Used) / float64(d.Memory.Total) * 100
		}
		if !partition && available {
			d.Memory.Cached = nil
		}
		if !partition && !available {
			d.Memory = nil
			d.Unavailable = append(d.Unavailable, "memory")
		}
	}
	if total, ok := mem["SwapTotal"]; ok {
		if free, ok := mem["SwapFree"]; ok && free <= total {
			d.Swap = &agentv1.MemoryStats{Total: total, Used: total - free}
			if total > 0 {
				d.Swap.UsedPercent = float64(total-free) / float64(total) * 100
			}
		}
	}
	if f := strings.Fields(strings.Join(sections["load"], " ")); len(f) >= 3 {
		a, aok := finite(f[0])
		b, bok := finite(f[1])
		c, cok := finite(f[2])
		if aok && bok && cok {
			d.Load = &agentv1.LoadStats{Load1: a, Load5: b, Load15: c}
		}
	}
	if d.Load == nil {
		d.Unavailable = append(d.Unavailable, "load")
	}
	for _, line := range sections["net"] {
		name, values, ok := strings.Cut(line, ":")
		f := strings.Fields(values)
		name = strings.TrimSpace(name)
		if !ok || name == "" || len(f) != 16 {
			continue
		}
		if len(d.Networks) >= 128 {
			d.Unavailable = append(d.Unavailable, "network_limit")
			break
		}
		recv, rok := number(f[0])
		sent, sok := number(f[8])
		recvPackets, rpok := number(f[1])
		sentPackets, spok := number(f[9])
		if !rok || !sok || !rpok || !spok {
			continue
		}
		sample.networks[name] = networkCounter{recv, sent}
		d.Networks = append(d.Networks, &agentv1.NetworkStats{Name: name, BytesRecv: recv, BytesSent: sent, PacketsRecv: recvPackets, PacketsSent: sentPackets, Loopback: name == "lo"})
	}
	if len(d.Networks) == 0 {
		d.Unavailable = append(d.Unavailable, "networks")
	}
	for _, line := range sections["disk"] {
		f := strings.Fields(line)
		if len(f) != 6 {
			continue
		}
		if len(d.Disks) >= 64 {
			d.Unavailable = append(d.Unavailable, "disk_limit")
			break
		}
		total, tok := number(f[1])
		used, uok := number(f[2])
		percent, pok := finite(strings.TrimSuffix(f[4], "%"))
		if !tok || !uok || !pok || percent > 100 || total > math.MaxUint64/1024 || used > total {
			continue
		}
		mount := strings.ReplaceAll(f[5], `\040`, " ")
		d.Disks = append(d.Disks, &agentv1.DiskStats{Mountpoint: mount, Total: total * 1024, Used: used * 1024, UsedPercent: percent})
	}
	if len(d.Disks) == 0 {
		d.Unavailable = append(d.Unavailable, "disks")
	}
	return sample, nil
}

func cpuDelta(before, after cpuCounter) (float64, bool) {
	if after.total <= before.total || after.idle < before.idle {
		return 0, false
	}
	total, idle := after.total-before.total, after.idle-before.idle
	if idle > total {
		return 0, false
	}
	return float64(total-idle) / float64(total) * 100, true
}

func statusFromSamples(before, after *linuxSample, id idgen.ID) (*Status, error) {
	result := &Status{Source: "ssh", ConnectionID: id, SampledAt: time.Now().UTC()}
	if after.uptime >= 0 {
		uptime := idgen.Long(after.uptime)
		result.Uptime = &uptime
	}
	valid := before != nil && before.boot != "" && before.boot == after.boot && before.uptime >= 0 && after.uptime > before.uptime
	if valid {
		if prev, ok := before.cpus["cpu"]; ok {
			if current, ok := after.cpus["cpu"]; ok {
				if v, ok := cpuDelta(prev, current); ok {
					result.CPUUsage = &v
				}
			}
		}
		cores := []string{}
		for name := range after.cpus {
			if name != "cpu" {
				cores = append(cores, name)
			}
		}
		sort.Slice(cores, func(i, j int) bool {
			a, _ := strconv.Atoi(cores[i][3:])
			b, _ := strconv.Atoi(cores[j][3:])
			return a < b
		})
		for index, name := range cores {
			prev, ok := before.cpus[name]
			v, vok := cpuDelta(prev, after.cpus[name])
			if !ok || !vok || name != "cpu"+strconv.Itoa(index) {
				after.details.CpuCoreUsage = nil
				break
			}
			after.details.CpuCoreUsage = append(after.details.CpuCoreUsage, v)
		}
		for _, n := range after.details.Networks {
			prev, ok := before.networks[n.Name]
			current := after.networks[n.Name]
			if ok && current.sent >= prev.sent && current.recv >= prev.recv {
				send := float64(current.sent-prev.sent) / (after.uptime - before.uptime)
				recv := float64(current.recv-prev.recv) / (after.uptime - before.uptime)
				n.SendRate = &send
				n.RecvRate = &recv
			}
		}
	}
	if result.CPUUsage == nil {
		after.details.Unavailable = append(after.details.Unavailable, "cpu_rate")
	}
	if len(after.details.CpuCoreUsage) == 0 {
		after.details.Unavailable = append(after.details.Unavailable, "cpu_core_usage")
	}
	for _, n := range after.details.Networks {
		if n.SendRate == nil || n.RecvRate == nil {
			after.details.Unavailable = append(after.details.Unavailable, "network_rate:"+n.Name)
		}
	}
	details, err := (protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}).Marshal(after.details)
	result.Details = details
	return result, err
}
