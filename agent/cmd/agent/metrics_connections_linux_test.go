package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestProcConnectionCount(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	write("tcp", "sl local_address rem_address st\n0: listener 0A\n1: time_wait 06\n")
	write("unix", "Num RefCount\n0: stream\n")
	write("udp", "header\n")
	if count := procConnectionCount(ctx, dir, "tcp"); count == nil || *count != 2 {
		t.Fatal("IPv4-only listener and TIME_WAIT should both count")
	}
	if count := procConnectionCount(ctx, dir, "udp"); count == nil || *count != 0 {
		t.Fatal("empty table should be a measured zero")
	}
	write("if_inet6", "loopback\n")
	write("udp6", "header\n0: bound\n")
	if procConnectionCount(ctx, dir, "tcp") != nil {
		t.Fatal("missing IPv6 table should not return a partial count")
	}
	if count := procConnectionCount(ctx, dir, "udp"); count == nil || *count != 1 {
		t.Fatal("missing TCP table should not affect UDP")
	}
	write("tcp6", "header\n\n  \t\n0: "+strings.Repeat("x", 128*1024)+"\n1: mapped")
	if count := procConnectionCount(ctx, dir, "tcp"); count == nil || *count != 4 {
		t.Fatal("count both families and skip empty lines")
	}
	write("udp", "")
	if procConnectionCount(ctx, dir, "udp") != nil {
		t.Fatal("a missing header should not return zero")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if procConnectionCount(canceled, dir, "tcp") != nil {
		t.Fatal("canceled read returned a count")
	}
}

func TestSocketRowsReadError(t *testing.T) {
	table := io.MultiReader(strings.NewReader("header\nrow\n"), iotest.ErrReader(os.ErrPermission))
	if _, err := countSocketRows(t.Context(), table); err != os.ErrPermission {
		t.Fatalf("partial table read: %v", err)
	}
}
