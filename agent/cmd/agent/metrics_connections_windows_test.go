package main

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsConnectionTables(t *testing.T) {
	for _, status := range []windows.Errno{windows.ERROR_SUCCESS, windows.ERROR_ACCESS_DENIED, windows.ERROR_INSUFFICIENT_BUFFER} {
		calls := 0
		value := windowsConnectionCount(t.Context(), func(buffer []uint32, size *uint32, family uintptr) windows.Errno {
			calls++
			if *size < 6000 {
				*size = 6000
				return windows.ERROR_INSUFFICIENT_BUFFER
			}
			if family == windows.AF_INET {
				buffer[0] = 4
				return windows.ERROR_SUCCESS
			}
			if family != windows.AF_INET6 {
				t.Fatalf("unexpected address family: %d", family)
			}
			buffer[0] = 5
			return status
		})
		if status == windows.ERROR_SUCCESS {
			if calls != 3 || value == nil || *value != 9 {
				t.Fatal("expected both families after buffer growth")
			}
		} else if value != nil {
			t.Fatal("failed IPv6 query must not return a partial result")
		}
	}
}
