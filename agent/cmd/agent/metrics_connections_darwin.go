package main

import (
	"context"

	"golang.org/x/sys/unix"
)

// Darwin maintains a PCB count per protocol across both address families.
// No lsof subprocess or per-process permissions are needed.
func connectionCount(ctx context.Context, protocol string) *uint32 {
	if ctx.Err() != nil {
		return nil
	}
	count, err := unix.SysctlUint32("net.inet." + protocol + ".pcbcount")
	if err != nil {
		return nil
	}
	return &count
}
