package main

import (
	"cmp"
	"context"
	"io"
	"os"
	"strconv"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/shirou/gopsutil/v4/common"
	"golang.org/x/sys/unix"
)

// Uptime and swap capacity share one syscall. Neither needs /proc/vmstat.
func uptimeAndSwap(context.Context) (int64, *agentv1.MemoryStats, error) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0, nil, err
	}
	return int64(info.Uptime), swapStats(&info), nil
}

func swapStats(info *unix.Sysinfo_t) *agentv1.MemoryStats {
	// On 32-bit Linux the kernel may report counts in units larger than a byte.
	total := uint64(info.Totalswap) * uint64(info.Unit)
	free := uint64(info.Freeswap) * uint64(info.Unit)
	swap := &agentv1.MemoryStats{Total: total, Used: total - free}
	if total > 0 {
		swap.UsedPercent = float64(swap.Used) / float64(total) * 100
	}
	return swap
}

func processCount(ctx context.Context) *uint32 {
	// Match gopsutil's proc root precedence and signed 32-bit PID range.
	env, _ := ctx.Value(common.EnvKey).(common.EnvMap)
	root := cmp.Or(env[common.HostProcEnvKey], os.Getenv("HOST_PROC"), "/proc")
	dir, err := os.Open(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	var total uint32
	for ctx.Err() == nil {
		names, err := dir.Readdirnames(256)
		if err == io.EOF {
			return &total
		}
		if err != nil {
			return nil
		}
		for _, name := range names {
			if name[0] < '0' || name[0] > '9' {
				continue
			}
			if _, err := strconv.ParseUint(name, 10, 31); err == nil {
				total++
			}
		}
	}
	return nil
}
