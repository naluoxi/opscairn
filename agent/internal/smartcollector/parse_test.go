package smartcollector

import (
	"context"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNVMeSemanticsAndLargeCounters(t *testing.T) {
	data := []byte(`{"device":{"protocol":"NVMe"},"model_name":"test","serial_number":"s","smart_status":{"passed":true},"nvme_smart_health_information_log":{"temperature":41,"percentage_used":120,"data_units_written_s":"340282366920938463463374607431768211455","media_errors":0,"num_err_log_entries":2,"available_spare":99,"available_spare_threshold":10,"unsafe_shutdowns":0,"warning_temp_time":2,"critical_comp_time":0,"temperature_sensors":[52,null]}}`)
	disk, err := Parse(data, "/dev/nvme0", "nvme", "NVMe", 64)
	if err != nil || disk.Health != "healthy" || disk.Status != "ok" {
		t.Fatal("nonzero historical error bit discarded valid health", err)
	}
	expected, _ := new(big.Int).SetString("340282366920938463463374607431768211455", 10)
	expected.Mul(expected, big.NewInt(512000))
	if *disk.Metrics["bytes_written"].Value != expected.String() {
		t.Fatal("large write counter lost precision")
	}
	if *disk.Metrics["remaining_life"].Value != "0" || *disk.Metrics["media_errors"].Value != "0" {
		t.Fatal("real zero or wear clamp lost")
	}
	if disk.Metrics["reallocated_sectors"].Value != nil || disk.Metrics["controller_temperature"].Value != nil {
		t.Fatal("invented bad block or controller semantics")
	}
	if len(disk.Sensors) != 2 || disk.Sensors[1].Value != nil || disk.Metrics["bytes_read"].Value != nil {
		t.Fatal("missing value became zero")
	}
	other, err := Parse(data, "/dev/nvme0n2", "nvme", "NVMe", 0)
	if err != nil || other.ID != disk.ID {
		t.Fatal("namespace identity counted twice")
	}
	partial, _ := Parse(data, "/dev/nvme0", "nvme", "NVMe", 4)
	if partial.Status != "partial" || partial.Health == "healthy" || partial.Metrics["media_errors"].Value == nil {
		t.Fatal("command failure discarded data or claimed healthy")
	}
	critical, _ := Parse(data, "/dev/nvme0", "nvme", "NVMe", 8)
	if critical.Health != "critical" {
		t.Fatal("health failure bit ignored")
	}
}
func TestATAAndStandby(t *testing.T) {
	data := []byte(`{"device":{"protocol":"ATA"},"smart_status":{"passed":false},"ata_smart_attributes":{"table":[{"id":5,"name":"Reallocated_Sector_Ct","raw":{"value":3}},{"id":197,"name":"Current_Pending_Sector","raw":{"value":0}},{"id":199,"name":"UDMA_CRC_Error_Count","raw":{"value":2}},{"id":241,"name":"Total_LBAs_Written","raw":{"value":1000}}]},"ata_smart_self_test_log":{"standard":{"table":[{"status":{"string":"Completed without error","value":0},"lifetime_hours":22}]}}}`)
	disk, err := Parse(data, "/dev/sda", "sat", "ATA", 8)
	if err != nil || disk.Health != "critical" || disk.SelfTest.Result != "Completed without error" {
		t.Fatal("overall health confused with self-test")
	}
	if *disk.Metrics["reallocated_sectors"].Value != "3" || *disk.Metrics["udma_crc_errors"].Value != "2" || disk.Metrics["bytes_written"].Value != nil {
		t.Fatal("ATA units or error counters misrepresented")
	}
	sleep, _ := Parse([]byte(`{"power_mode":{"name":"STANDBY","ata_value":0}}`), "/dev/sda", "sat", "ATA", 3)
	if sleep.Status != "sleeping" || sleep.Health != "unknown" {
		t.Fatal("standby was reported as failure or healthy")
	}
	if _, err := Parse([]byte("invalid"), "/dev/sda", "sat", "ATA", 2); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}
func TestDiscoveryRawBindingAndCommandBounds(t *testing.T) {
	directory := t.TempDir()
	binary := filepath.Join(directory, "smartctl")
	if runtime.GOOS == "windows" {
		// Windows searches trusted installation directories, never PATH.
		t.Setenv("ProgramW6432", directory)
		binary = filepath.Join(directory, "smartmontools", "bin", "smartctl.exe")
		if err := os.MkdirAll(filepath.Dir(binary), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(binary, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	if runtime.GOOS == "windows" {
		// A bundled smartctl.exe takes precedence over ProgramW6432.
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		bundled := filepath.Join(filepath.Dir(executable), "smartctl.exe")
		if info, err := os.Stat(bundled); err == nil && info.Mode().IsRegular() {
			binary = bundled
		}
	}
	var calls [][]string
	collector := Collector{powerState: func(device) string { return "active" }, Run: func(ctx context.Context, path string, args ...string) ([]byte, int, bool) {
		calls = append(calls, args)
		if path != binary {
			t.Fatal("wrong backend path")
		}
		if len(args) == 1 {
			return []byte("smartctl 7.5 test\n"), 0, false
		}
		if args[1] == "--scan" {
			if runtime.GOOS == "windows" {
				return []byte(`{"devices":[{"name":"/dev/pd0","type":"nvme","protocol":"NVMe"},{"name":"/dev/pd0","type":"nvme","protocol":"NVMe"},{"name":"/dev/nvme0","type":"nvme","protocol":"NVMe"}]}`), 0, false
			}
			return []byte(`{"devices":[{"name":"/dev/nvme0","type":"nvme","protocol":"NVMe"},{"name":"/dev/nvme0n2","type":"nvme","protocol":"NVMe"},{"name":"/etc/passwd","type":"auto"}]}`), 0, false
		}
		if args[0] == "--json=ov" {
			return []byte(`{"model_name":"test","serial_number":"one","smart_status":{"passed":true},"smartctl":{"output":["original  text"]}}`), 64, false
		}
		return []byte(`{"model_name":"test","serial_number":"one","smart_status":{"passed":true}}`), 0, false
	}}
	snapshot := collector.Refresh(context.Background())
	if len(snapshot.Disks) != 1 {
		t.Fatalf("namespace duplicate or arbitrary path admitted: %d", len(snapshot.Disks))
	}
	raw := collector.Raw(context.Background(), snapshot.Disks[0].ID)
	if raw.Code != "" || raw.Text != "original  text\n" {
		t.Fatal("raw text reconstructed or nonzero health status rejected")
	}
	before := len(calls)
	if collector.Raw(context.Background(), strings.Repeat("a", 64)).Code == "" || len(calls) != before {
		t.Fatal("undiscovered device executed")
	}
	for _, args := range calls {
		if len(args) > 2 && (args[0] == "-a" || args[1] == "-a") {
			protected := false
			for i, arg := range args {
				if arg == "-n" && i+1 < len(args) && args[i+1] == "standby,3,5" {
					protected = true
				}
			}
			if !protected {
				t.Fatal("read without low-power protection")
			}
		}
		for _, arg := range args {
			if arg == "-t" || arg == "-s" {
				t.Fatal("mutating diagnostic option")
			}
		}
	}
	output := boundedOutput{}
	data := []byte(strings.Repeat("x", 2<<20))
	_, _ = output.Write(data)
	if !output.truncated || output.Len() != 1<<20 {
		t.Fatal("output limit not enforced")
	}
	encoded, _ := json.Marshal(snapshot)
	if !json.Valid(encoded) {
		t.Fatal("invalid snapshot")
	}
}

func TestStructuredSelfTestOutcomes(t *testing.T) {
	for _, item := range []struct{ json, outcome string }{
		{`{"nvme_self_test_log":{"table":[{"self_test_result":{"value":0,"string":"Completed without error"}}]}}`, "passed"},
		{`{"nvme_self_test_log":{"table":[{"self_test_result":{"value":7,"string":"Completed: failed segments"}}]}}`, "failed"},
		{`{"nvme_self_test_log":{"table":[{"self_test_result":{"value":1,"string":"Aborted"}}]}}`, ""},
		{`{"ata_smart_self_test_log":{"standard":{"table":[{"status":{"passed":true,"string":"Completed without error"}}]}}}`, "passed"},
		{`{"ata_smart_self_test_log":{"standard":{"table":[{"status":{"passed":false,"string":"Completed: read failure"}}]}}}`, "failed"},
		{`{"ata_smart_self_test_log":{"standard":{"table":[{"status":{"value":16,"string":"Aborted by host"}}]}}}`, ""},
	} {
		d, err := Parse([]byte(item.json), "/dev/test", "ata", "ATA", 0)
		if err != nil || d.SelfTest.Outcome != item.outcome {
			t.Fatalf("self-test outcome=%q want=%q err=%v", d.SelfTest.Outcome, item.outcome, err)
		}
	}
}
