//go:build !windows

package smartcollector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func strategyFixture(t *testing.T, version, protocol string) (*Collector, *time.Time, *int) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "smartctl"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	now := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	calls := 0
	c := &Collector{Now: func() time.Time { return now }, powerState: func(device) string { return "active" }}
	c.IOStats = func(device) (uint64, error) { return 0, nil }
	c.ReadFile = func(path string) ([]byte, error) {
		if strings.HasSuffix(path, "rotational") {
			return []byte("0"), nil
		}
		if strings.HasSuffix(path, "/stat") {
			return []byte("0 0 0 0 0 0 0 0 0 0 0"), nil
		}
		return nil, os.ErrNotExist
	}
	c.Run = func(_ context.Context, _ string, args ...string) ([]byte, int, bool) {
		if args[0] == "--version" {
			return []byte("smartctl " + version), 0, false
		}
		if args[1] == "--scan" {
			return []byte(fmt.Sprintf(`{"devices":[{"name":"/dev/nvme0","type":"nvme","protocol":%q},{"name":"/dev/nvme0n2","type":"nvme","protocol":%q}]}`, protocol, protocol)), 0, false
		}
		calls++
		return []byte(`{"model_name":"test","serial_number":"one","smart_status":{"passed":true},"temperature":{"current":40},"smartctl":{"output":["original  text",""]}}`), 0, false
	}
	return c, &now, &calls
}

func TestScheduledDedupTemperatureAndRawSingleRead(t *testing.T) {
	c, now, calls := strategyFixture(t, "7.5", "NVMe")
	first := c.Poll(context.Background())
	if *calls != 1 || len(first.Disks) != 1 || first.Disks[0].SampledAt == nil ||
		first.Disks[0].FullSequence != first.CollectionSequence || first.Disks[0].TemperatureSequence != first.CollectionSequence {
		t.Fatal("read-before-dedup or missing time", *calls)
	}
	*now = now.Add(10 * time.Second)
	cached := c.Poll(context.Background())
	if *calls != 1 || cached.CollectionSequence <= first.CollectionSequence ||
		cached.Disks[0].FullSequence != first.CollectionSequence || cached.Disks[0].TemperatureSequence != first.CollectionSequence {
		t.Fatal("sampled before due")
	}
	temp := "42"
	c.Temperature = func(device) (*string, bool) { return &temp, true }
	*now = now.Add(20 * time.Second)
	second := c.Poll(context.Background())
	if *calls != 1 || *second.Disks[0].Metrics["temperature"].Value != "42" || !second.Disks[0].SampledAt.Equal(*first.Disks[0].SampledAt) ||
		second.Disks[0].FullSequence != first.CollectionSequence || second.Disks[0].TemperatureSequence != second.CollectionSequence {
		t.Fatal("hwmon duplicated SMART or refreshed full timestamp")
	}
	raw := c.Raw(context.Background(), first.Disks[0].ID)
	if *calls != 2 || raw.Text != "original  text\n\n" || raw.Code != "" {
		t.Fatal("raw did not use single same-identity JSON", raw, *calls)
	}
}

func TestOldBackendDoesNotDropATAPowerGuard(t *testing.T) {
	c, _, calls := strategyFixture(t, "7.2", "ATA")
	snap := c.Poll(context.Background())
	if *calls != 0 || len(snap.Disks) == 0 || snap.Disks[0].Code != "power_guard_unsupported" {
		t.Fatal("old backend queried without unknown-power protection")
	}
	if c.Raw(context.Background(), snap.Disks[0].ID).Code != "power_guard_unsupported" || *calls != 0 {
		t.Fatal("raw bypassed guard")
	}
	if backendPowerGuard("smartctl 7.2") || !backendPowerGuard("smartctl 7.3") {
		t.Fatal("version boundary")
	}
}

func TestReadFailureBackoffAndIdentityChange(t *testing.T) {
	c, now, calls := strategyFixture(t, "7.5", "NVMe")
	first := c.Poll(context.Background())
	run := c.Run
	c.Run = func(ctx context.Context, binary string, args ...string) ([]byte, int, bool) {
		if args[0] == "--version" || args[1] == "--scan" {
			return run(ctx, binary, args...)
		}
		*calls++
		return []byte(`{}`), 4, false
	}
	*now = now.Add(30 * time.Second)
	c.Poll(context.Background())
	*now = now.Add(5 * time.Second)
	c.Poll(context.Background())
	if *calls != 2 {
		t.Fatal("failure was retried before backoff", *calls)
	}
	c.Run = func(context.Context, string, ...string) ([]byte, int, bool) {
		*calls++
		return []byte(`{"model_name":"test","serial_number":"replaced","smartctl":{"output":["new disk"]}}`), 0, false
	}
	if raw := c.Raw(context.Background(), first.Disks[0].ID); raw.Code == "" || raw.Text != "" {
		t.Fatal("same-call identity mismatch accepted")
	}
	if backoff(10) != 16*time.Minute {
		t.Fatal("unbounded backoff")
	}
}

func TestSamplingThresholdsAndHysteresis(t *testing.T) {
	c, now, _ := strategyFixture(t, "7.5", "NVMe")
	state := &sampleState{}
	state.disk.Metrics = map[string]diskhealth.Value{}
	d := device{Name: "/dev/nvme0", Protocol: "NVMe"}
	hot := "61"
	state.disk.Metrics["temperature"] = metric(&hot, "°C", "")
	if c.interval(d, "nvme", state, *now) != 10*time.Second {
		t.Fatal("hot interval")
	}
	hot = "58"
	*now = now.Add(30 * time.Second)
	if c.interval(d, "nvme", state, *now) != 10*time.Second {
		t.Fatal("lost hysteresis")
	}
	hot = "55"
	*now = now.Add(30 * time.Second)
	if c.interval(d, "nvme", state, *now) != 30*time.Second {
		t.Fatal("cool exit")
	}
	*now = now.Add(5 * time.Minute)
	if c.interval(d, "nvme", state, *now) != 120*time.Second {
		t.Fatal("stable idle interval")
	}
}

func TestRawRechecksPowerAfterWaitingForReader(t *testing.T) {
	c, _, calls := strategyFixture(t, "7.5", "NVMe")
	snap := c.Poll(context.Background())
	var suspended atomic.Bool
	c.powerState = func(device) string {
		if suspended.Load() {
			return "suspended"
		}
		return "active"
	}
	c.opMu.Lock()
	started := make(chan struct{})
	result := make(chan diskhealth.RawResponse, 1)
	go func() { close(started); result <- c.Raw(context.Background(), snap.Disks[0].ID) }()
	<-started
	suspended.Store(true)
	c.opMu.Unlock()
	raw := <-result
	if raw.Code == "" || *calls != 1 {
		t.Fatal("queued raw bypassed last power check", raw.Code, *calls)
	}
}

func TestLightIdentityChangeDoesNotClaimFullSample(t *testing.T) {
	c, now, _ := strategyFixture(t, "7.5", "NVMe")
	c.Poll(context.Background())
	*now = now.Add(30 * time.Second)
	c.Temperature = func(device) (*string, bool) { return nil, false }
	c.Run = func(context.Context, string, ...string) ([]byte, int, bool) {
		return []byte(`{"model_name":"test","serial_number":"replacement","smart_status":{"passed":true}}`), 0, false
	}
	changed := c.Poll(context.Background())
	if changed.Disks[0].SampledAt != nil || changed.Disks[0].ExpiresAt != nil {
		t.Fatal("light sample claimed full sample after replacement")
	}
	full := c.Poll(context.Background())
	if full.Disks[0].SampledAt == nil {
		t.Fatal("replacement did not schedule a full read")
	}
}

func TestPollUsesFreshTemperatureForNextDeadline(t *testing.T) {
	c, now, _ := strategyFixture(t, "7.5", "NVMe")
	c.Poll(context.Background())
	state := c.entries["nvme:nvme0"]
	*now = now.Add(5 * time.Minute)
	state.idleSince = now.Add(-10 * time.Minute)
	state.next = *now
	fresh := "65"
	c.Temperature = func(device) (*string, bool) { return &fresh, true }
	c.Poll(context.Background())
	if state.next.Sub(*now) != 10*time.Second {
		t.Fatal("new hot sample retained idle interval", state.next.Sub(*now))
	}
	fresh = "54"
	*now = now.Add(10 * time.Second)
	c.Poll(context.Background())
	if state.next.Sub(*now) != 120*time.Second {
		t.Fatal("fresh cooling did not leave fast interval", state.next.Sub(*now))
	}
}

func TestLightSampleRetainsCurrentHealthAndOldFullTime(t *testing.T) {
	c, now, _ := strategyFixture(t, "7.5", "NVMe")
	first := c.Poll(context.Background())
	*now = now.Add(30 * time.Second)
	c.Temperature = func(device) (*string, bool) { return nil, false }
	c.Run = func(context.Context, string, ...string) ([]byte, int, bool) {
		return []byte(`{"model_name":"test","serial_number":"one","smart_status":{"passed":false},"temperature":{"current":50}}`), 8, false
	}
	second := c.Poll(context.Background())
	if second.Disks[0].Health != "critical" || !second.Disks[0].SampledAt.Equal(*first.Disks[0].SampledAt) {
		t.Fatal("light health discarded or full time advanced")
	}
}

func TestSamplingConfigValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sampling.json")
	if err := os.WriteFile(path, []byte(`{"nvme_temperature":"45s","hot_celsius":65,"cool_celsius":60}`), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := LoadConfig(path)
	if err != nil || config.NVMeTemperature != 45*time.Second || config.HDDTemperature != 10*time.Minute {
		t.Fatal("partial config lost defaults", err)
	}
	_ = os.WriteFile(path, []byte(`{"nvme_temperature":"0s"}`), 0600)
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("invalid sampling interval accepted")
	}
}

func TestRawPowerRefusalWithoutIdentityDoesNotReturnText(t *testing.T) {
	c, _, _ := strategyFixture(t, "7.5", "ATA")
	first := c.Poll(context.Background())
	for _, test := range []struct {
		body string
		exit int
		code string
	}{
		{`{"power_mode":{"name":"STANDBY"}}`, 3, "standby"},
		{`{}`, 5, "power_state_unavailable"},
	} {
		c.Run = func(context.Context, string, ...string) ([]byte, int, bool) {
			return []byte(test.body), test.exit, false
		}
		raw := c.Raw(context.Background(), first.Disks[0].ID)
		if raw.Code != test.code || raw.Text != "" {
			t.Fatal("identity-less power refusal misclassified", raw)
		}
	}
}

func TestUnsafeAndUnknownPassThroughIsNotRead(t *testing.T) {
	for _, d := range []device{
		{Type: "jmb39x,0", Protocol: "ATA"},
		{Type: "jms56x,0", Protocol: "ATA"},
		{Type: "scsi", Protocol: "SCSI"},
	} {
		if readOnlyProtocol(d) {
			t.Fatal("unsafe or unknown power guard backend enabled", d)
		}
	}
	if !readOnlyProtocol(device{Type: "sat", Protocol: "ATA"}) {
		t.Fatal("normal SAT rejected")
	}
}

func TestNamespaceDiscoveryReadsControllerWideHealth(t *testing.T) {
	c, _, _ := strategyFixture(t, "7.5", "NVMe")
	run := c.Run
	reads := 0
	c.Run = func(ctx context.Context, binary string, args ...string) ([]byte, int, bool) {
		if len(args) > 1 && args[1] == "--scan" {
			return []byte(`{"devices":[{"name":"/dev/nvme0n2","type":"nvme,2","protocol":"NVMe"}]}`), 0, false
		}
		if len(args) > 1 {
			reads++
			if args[len(args)-1] != "/dev/nvme0" || args[len(args)-2] != "nvme" {
				t.Fatal("namespace-only health sampled", args)
			}
		}
		return run(ctx, binary, args...)
	}
	c.Poll(context.Background())
	if reads != 1 {
		t.Fatal("controller not sampled once", reads)
	}
}

func TestLightMissingTemperatureNeverRefreshesCachedObservation(t *testing.T) {
	c, now, _ := strategyFixture(t, "7.5", "NVMe")
	first := c.Poll(context.Background())
	original := *first.Disks[0].TemperatureAt
	*now = now.Add(30 * time.Second)
	c.Temperature = func(device) (*string, bool) { return nil, false }
	c.Run = func(context.Context, string, ...string) ([]byte, int, bool) {
		return []byte(`{"model_name":"test","serial_number":"one","smart_status":{"passed":true}}`), 0, false
	}
	second := c.Poll(context.Background())
	d := second.Disks[0]
	if d.TemperatureAt == nil || !d.TemperatureAt.Equal(original) || d.TemperatureExpiresAt != nil || d.TemperatureStatus != "unavailable" {
		t.Fatal("missing temperature renewed the cached sample", d.TemperatureAt, d.TemperatureExpiresAt, d.TemperatureStatus)
	}
	if !d.SampledAt.Equal(*first.Disks[0].SampledAt) {
		t.Fatal("missing temperature renewed full collection")
	}
}

func TestNewPolicyDiscardsSamplesButKeepsDiscovery(t *testing.T) {
	c, now, calls := strategyFixture(t, "7.5", "NVMe")
	first := c.Poll(context.Background())
	before := *calls
	if first.Disks[0].SampledAt == nil {
		t.Fatal("missing initial full observation")
	}
	c.ResetSamples()
	*now = now.Add(time.Second)
	next := c.Poll(context.Background())
	if *calls != before+1 || next.Disks[0].SampledAt == nil || !next.Disks[0].SampledAt.After(*first.Disks[0].SampledAt) {
		t.Fatal("new policy reused prior full observation")
	}
}
