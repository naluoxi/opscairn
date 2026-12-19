package main

import (
	"context"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ipHelper = windows.NewLazySystemDLL("iphlpapi.dll")
	tcpTable = ipHelper.NewProc("GetExtendedTcpTable")
	udpTable = ipHelper.NewProc("GetExtendedUdpTable")
)

func connectionCount(ctx context.Context, protocol string) *uint32 {
	// OWNER_PID tables support both IPv4 and IPv6. Only read the common
	// dwNumEntries header, without decoding endpoints or looking up owners.
	const (
		tcpTableOwnerPIDAll = 5
		udpTableOwnerPID    = 1
	)
	table, class := tcpTable, uintptr(tcpTableOwnerPIDAll)
	if protocol == "udp" {
		table, class = udpTable, udpTableOwnerPID
	}
	return windowsConnectionCount(ctx, func(buffer []uint32, size *uint32, family uintptr) windows.Errno {
		status, _, _ := table.Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(size)), 0, family, class, 0)
		return windows.Errno(status)
	})
}

func windowsConnectionCount(ctx context.Context, read func([]uint32, *uint32, uintptr) windows.Errno) *uint32 {
	var total uint32
	buffer := make([]uint32, 1024)
	for _, family := range []uintptr{windows.AF_INET, windows.AF_INET6} {
		for attempt := 0; ; attempt++ {
			if ctx.Err() != nil || attempt == 4 {
				return nil
			}
			size := uint32(len(buffer) * 4)
			switch read(buffer, &size, family) {
			case windows.ERROR_INSUFFICIENT_BUFFER:
				if size < 4 || size > 64<<20 {
					return nil
				}
				buffer = make([]uint32, (size+3)/4)
				continue
			case windows.ERROR_SUCCESS:
				total += buffer[0]
			default:
				return nil
			}
			break
		}
	}
	return &total
}
