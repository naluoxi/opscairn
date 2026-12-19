package main

import (
	"context"
	"math"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
)

func TestCPUModelSummary(t *testing.T) {
	for _, test := range []struct {
		name   string
		models []string
		want   string
	}{
		{"heterogeneous", []string{"Cortex-A55", "Cortex-A55", "Cortex-A76", "Cortex-A76"}, "Cortex-A55 + Cortex-A76"},
		{"homogeneous", []string{"Apple M4", "Apple M4"}, "Apple M4"},
		{"empty records", []string{"", " Cortex-A76 ", "Cortex-A76"}, "Cortex-A76"},
		{"unavailable", nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var infos []cpu.InfoStat
			for _, model := range test.models {
				infos = append(infos, cpu.InfoStat{ModelName: model})
			}
			if got := cpuModelSummary(infos); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestNetworkRatesResetAndFirstSample(t *testing.T) {
	now := time.Now()
	before := networkSample{100, 200, now}
	send, recv, ok := networkRates(before, networkSample{400, 800, now.Add(3 * time.Second)})
	if !ok || send != 100 || recv != 200 {
		t.Fatal("incorrect rate")
	}
	for _, next := range []networkSample{{99, 800, now.Add(time.Second)}, {400, 199, now.Add(time.Second)}, {400, 800, now}} {
		if _, _, ok := networkRates(before, next); ok {
			t.Fatal("counter reset or invalid interval accepted")
		}
	}
}

func TestMetricsCollectRealSystem(t *testing.T) {
	if testing.Short() {
		t.Skip("real host metric collection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	collector := metricsCollector{}
	metric, err := collector.collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if metric.Details == nil || metric.Details.Memory == nil || len(metric.Details.Disks) == 0 {
		t.Fatal("missing required metric groups")
	}
	if metric.Details.ConnectionCount != nil || slices.Contains(metric.Details.Unavailable, "connection_count") {
		t.Fatal("new samples must not report a legacy total")
	}
	for key, value := range map[string]*uint32{
		"tcp_connection_count": metric.Details.TcpConnectionCount,
		"udp_connection_count": metric.Details.UdpConnectionCount,
	} {
		if (value == nil) != slices.Contains(metric.Details.Unavailable, key) {
			t.Fatalf("%s must be either present or marked unavailable", key)
		}
	}
	if runtime.GOOS == "windows" {
		seen := make(map[string]bool)
		for _, disk := range metric.Details.Disks {
			key := strings.ToUpper(strings.TrimRight(disk.Mountpoint, "/\\"))
			if seen[key] {
				t.Fatalf("duplicate Windows disk: %q", disk.Mountpoint)
			}
			seen[key] = true
		}
	}
	if math.IsNaN(metric.CpuUsage) || metric.CpuUsage < 0 || metric.CpuUsage > 100 {
		t.Fatal("invalid CPU percentage")
	}
	if len(metric.Details.CpuCoreUsage) == 0 {
		t.Fatal("missing per-core CPU samples")
	}
	for _, usage := range metric.Details.CpuCoreUsage {
		if math.IsNaN(usage) || math.IsInf(usage, 0) || usage < 0 || usage > 100 {
			t.Fatal("invalid per-core CPU percentage")
		}
	}
	memory := metric.Details.Memory
	if memory.Free == nil || memory.GetFree() > memory.Total {
		t.Fatal("missing or invalid free memory")
	}
	if runtime.GOOS == "linux" && memory.Cached == nil {
		t.Fatal("missing Linux cache measurement")
	}
	if runtime.GOOS != "linux" && memory.Cached != nil {
		t.Fatal("unsupported cache must not be reported as zero")
	}
	for _, network := range metric.Details.Networks {
		if network.SendRate != nil || network.RecvRate != nil {
			t.Fatal("first network sample must not invent rates")
		}
	}
}
