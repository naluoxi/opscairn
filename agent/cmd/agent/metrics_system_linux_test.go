package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/shirou/gopsutil/v4/common"
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"
)

func TestSwapStats(t *testing.T) {
	for _, tc := range []struct {
		name    string
		info    unix.Sysinfo_t
		total   uint64
		used    uint64
		percent float64
	}{
		{"none", unix.Sysinfo_t{Unit: 1}, 0, 0, 0},
		{"all free", unix.Sysinfo_t{Totalswap: 1024, Freeswap: 1024, Unit: 1}, 1024, 0, 0},
		{"large", unix.Sysinfo_t{Totalswap: 1 << 23, Freeswap: 1 << 21, Unit: 4096}, 32 << 30, 24 << 30, 75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			swap := swapStats(&tc.info)
			if swap.Total != tc.total || swap.Used != tc.used || swap.UsedPercent != tc.percent {
				t.Fatalf("unexpected swap counters: %v", swap)
			}
		})
	}
}

func TestUptimeAndSwapWithoutVMStat(t *testing.T) {
	ctx := context.WithValue(t.Context(), common.EnvKey, common.EnvMap{common.HostProcEnvKey: t.TempDir()})
	uptime, swap, err := uptimeAndSwap(ctx)
	if err != nil || uptime < 0 || swap == nil || swap.Used > swap.Total {
		t.Fatalf("without vmstat: uptime=%d swap=%v error=%v", uptime, swap, err)
	}
}

func TestProcessCount(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	t.Setenv("HOST_PROC", root)
	if got := processCount(ctx); got == nil || *got != 0 {
		t.Fatal("empty process directory should count as zero")
	}
	dir := t.TempDir()
	withRoot := context.WithValue(ctx, common.EnvKey, common.EnvMap{common.HostProcEnvKey: dir})
	add := func(name string) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 513; i++ {
		add(strconv.Itoa(i))
	}
	for _, name := range []string{"self", "0", "0001", "-1", "+1", "1x", "1_2", "2147483647", "2147483648"} {
		add(name)
	}
	want, err := process.PidsWithContext(withRoot)
	got := processCount(withRoot)
	if err != nil || got == nil || int(*got) != len(want) || len(want) != 516 {
		t.Fatalf("process count %v differs from gopsutil %d: %v", got, len(want), err)
	}
	canceled, cancel := context.WithCancel(withRoot)
	cancel()
	if processCount(canceled) != nil {
		t.Fatal("canceled read returned a count")
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(root, 0000); err != nil {
			t.Fatal(err)
		}
		got := processCount(ctx)
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		if got != nil {
			t.Fatal("unreadable process directory returned a count")
		}
	}
	invalid := filepath.Join(root, "invalid")
	t.Setenv("HOST_PROC", invalid)
	if processCount(ctx) != nil {
		t.Fatal("missing process directory returned a count")
	}
	if err := os.WriteFile(invalid, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if processCount(ctx) != nil {
		t.Fatal("directory read error returned a count")
	}
}
