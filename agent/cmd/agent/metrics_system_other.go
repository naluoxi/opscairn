//go:build !linux

package main

import (
	"context"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
	"google.golang.org/protobuf/proto"
)

func uptimeAndSwap(ctx context.Context) (int64, *agentv1.MemoryStats, error) {
	uptime, err := host.UptimeWithContext(ctx)
	if err != nil {
		return 0, nil, err
	}
	swap, err := mem.SwapMemoryWithContext(ctx)
	if err != nil {
		return int64(uptime), nil, nil
	}
	return int64(uptime), &agentv1.MemoryStats{Total: swap.Total, Used: swap.Used, UsedPercent: swap.UsedPercent}, nil
}

func processCount(ctx context.Context) *uint32 {
	pids, err := process.PidsWithContext(ctx)
	if err != nil {
		return nil
	}
	return proto.Uint32(uint32(len(pids)))
}

type connectionCounter struct{}

func (connectionCounter) count(ctx context.Context, protocol string) *uint32 {
	return connectionCount(ctx, protocol)
}
