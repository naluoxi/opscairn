package sshaccess

import (
	"context"
	"encoding/json"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

const statusFixture = `
@opscairn:system
fixture-host
6.1
x86_64
@opscairn:os
PRETTY_NAME="Fixture Linux"
VERSION_ID="1"
@opscairn:cpuinfo
model name : fixture cpu
model name : fixture cpu
@opscairn:stat
cpu 100 0 50 850 0 0 0 0 999 999
cpu0 100 0 50 850 0 0 0 0 999 999
@opscairn:uptime
100.00 99.00
@opscairn:boot
fixture-boot
@opscairn:mem
MemTotal: 1000 kB
MemFree: 200 kB
MemAvailable: 400 kB
Cached: 150 kB
SReclaimable: 50 kB
SwapTotal: 0 kB
SwapFree: 0 kB
@opscairn:load
0.10 0.20 0.30 1/10 123
@opscairn:net
eth0: 1000 1 0 0 0 0 0 0 2000 2 0 0 0 0 0 0
@opscairn:disk
Filesystem 1024-blocks Used Available Capacity Mounted on
/dev/test 1000 400 600 40% /
@opscairn:end
`

func TestStatusParsingAndDeltas(t *testing.T) {
	before, err := parseLinuxSample(statusFixture)
	if err != nil {
		t.Fatal(err)
	}
	after, err := parseLinuxSample(strings.NewReplacer("100 0 50 850", "130 0 70 900", "100.00 99.00", "102.00 100.00", "1000 1 0 0 0 0 0 0 2000", "1200 1 0 0 0 0 0 0 2400").Replace(statusFixture))
	if err != nil {
		t.Fatal(err)
	}
	result, err := statusFromSamples(before, after, 123)
	if err != nil {
		t.Fatal(err)
	}
	if result.CPUUsage == nil || *result.CPUUsage != 50 || after.details.CpuCoreUsage[0] != 50 {
		t.Fatal("CPU delta includes guest or wrong idle")
	}
	if *after.details.Networks[0].SendRate != 200 || *after.details.Networks[0].RecvRate != 100 {
		t.Fatal("bad network rate")
	}
	if after.details.System.CpuModel != "fixture cpu" || after.details.Memory.GetCached() != 200*1024 || after.details.Disks[0].Total != 1000*1024 {
		t.Fatal("bad static parsing")
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"uptime_seconds":"102"`) || !strings.Contains(string(raw), `"total":"1024000"`) {
		t.Fatal("64-bit integers must be strings")
	}
}
func TestStatusMissingResetAndMalformed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before string
		after  string
	}{
		{"first", "", statusFixture},
		{"reboot", statusFixture, strings.ReplaceAll(statusFixture, "fixture-boot", "new-boot")},
		{"counter-reset", statusFixture, strings.NewReplacer("100.00 99.00", "101.00 99.00", "100 0 50 850", "1 0 1 1", "1000 1 0 0 0 0 0 0 2000", "1 1 0 0 0 0 0 0 2").Replace(statusFixture)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before *linuxSample
			if tc.before != "" {
				before, _ = parseLinuxSample(tc.before)
			}
			after, err := parseLinuxSample(tc.after)
			if err != nil {
				t.Fatal(err)
			}
			result, err := statusFromSamples(before, after, 1)
			if err != nil || result.CPUUsage != nil || len(after.details.CpuCoreUsage) != 0 || after.details.Networks[0].SendRate != nil {
				t.Fatal("missing/reset sample fabricated rates", err)
			}
		})
	}
	if _, err := parseLinuxSample(strings.ReplaceAll(statusFixture, "@opscairn:end", "")); err == nil {
		t.Fatal("truncated sample accepted")
	}
	raw := strings.NewReplacer("1000 kB", "NaN kB", "0.10 0.20 0.30", "NaN Inf -1", "100 0 50 850", "bad 0 50 850").Replace(statusFixture)
	sample, err := parseLinuxSample(raw)
	if err != nil {
		t.Fatal(err)
	}
	if sample.details.Memory != nil || sample.details.Load != nil || len(sample.cpus) != 0 {
		t.Fatal("malformed numeric values accepted")
	}
	if _, ok := cpuDelta(cpuCounter{10, 5}, cpuCounter{20, 30}); ok {
		t.Fatal("invalid idle delta accepted")
	}
}
func TestStatusFixedCommandOnLocalLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-only collector")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "/bin/sh", "-c", linuxStatusCommand).Output()
	if err != nil {
		t.Fatal(err)
	}
	sample, err := parseLinuxSample(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if sample.details.System.Os != "linux" || sample.details.Memory == nil || sample.uptime < 0 || len(sample.cpus) == 0 {
		t.Fatal("local Linux collection incomplete")
	}
}
func TestStatusOutputLimit(t *testing.T) {
	var b limitedStatusBuffer
	if _, err := b.Write(make([]byte, statusOutputLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("x")); err == nil {
		t.Fatal("unbounded output")
	}
}

func TestStatusMissingMemoryAndSparseCores(t *testing.T) {
	raw := strings.NewReplacer("MemAvailable: 400 kB\n", "", "MemFree: 200 kB\n", "").Replace(statusFixture)
	sample, err := parseLinuxSample(raw)
	if err != nil || sample.details.Memory != nil {
		t.Fatal("missing memory inputs must not become zero usage", err)
	}
	before, _ := parseLinuxSample(statusFixture)
	after, _ := parseLinuxSample(strings.NewReplacer("cpu0 ", "cpu2 ", "100.00 99.00", "101.00 99.00").Replace(statusFixture))
	if _, err := statusFromSamples(before, after, 1); err != nil || len(after.details.CpuCoreUsage) != 0 {
		t.Fatal("sparse/hotplugged core must not be relabeled as core zero", err)
	}
}
