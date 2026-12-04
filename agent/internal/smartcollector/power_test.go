//go:build !windows

package smartcollector

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPowerCheckDoesNotWakeOrFallback(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "smartctl"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	for _, state := range []string{"suspended", "unknown"} {
		calls := 0
		collector := Collector{powerState: func(device) string { return state }, Run: func(_ context.Context, _ string, args ...string) ([]byte, int, bool) {
			calls++
			if len(args) == 1 {
				return []byte("smartctl 7.5 test"), 0, false
			}
			if args[1] == "--scan" {
				return []byte(`{"devices":[{"name":"/dev/nvme0","type":"nvme","protocol":"NVMe"}]}`), 0, false
			}
			t.Fatal("attempted read while device power was not confirmed active")
			return nil, 0, false
		}}
		snapshot := collector.Refresh(context.Background())
		if calls != 2 || len(snapshot.Disks) != 1 || snapshot.Disks[0].Health != "unknown" {
			t.Fatal("sleeping/unknown device misreported")
		}
		_ = collector.Raw(context.Background(), snapshot.Disks[0].ID)
		if calls != 2 {
			t.Fatal("raw output bypassed power guard")
		}
	}
}
func TestOldBackendIsNotParsedAsHealthy(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "smartctl"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	collector := Collector{Run: func(context.Context, string, ...string) ([]byte, int, bool) {
		return []byte("smartctl 6.5 old"), 0, false
	}}
	snapshot := collector.Refresh(context.Background())
	if snapshot.Code != "json_unsupported" || len(snapshot.Disks) != 0 {
		t.Fatal("old backend fabricated health")
	}
	t.Setenv("PATH", t.TempDir())
	snapshot = collector.Refresh(context.Background())
	if snapshot.Code != "backend_missing" {
		t.Fatal("missing backend not reported")
	}
}
