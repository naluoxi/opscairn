package smartcollector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/proto/diskhealth"
)

type Runner func(context.Context, string, ...string) ([]byte, int, bool)
type device struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Protocol string `json:"protocol"`
	media    string
}

func Supported() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "windows" || runtime.GOOS == "darwin"
}

type Collector struct {
	IOStats     func(device) (uint64, error)
	discoverAt  time.Time
	sequence    int64
	version     string
	scan        []device
	opMu        sync.Mutex
	entries     map[string]*sampleState
	Now         func() time.Time
	ReadFile    func(string) ([]byte, error)
	Temperature func(device) (*string, bool)
	Config      Config
	guard       bool
	Run         Runner
	powerState  func(device) string
	devices     map[string]device
	binary      string
}
type boundedOutput struct {
	bytes.Buffer
	truncated bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	left := diskhealth.MaxBytes - b.Len()
	if len(p) > left {
		p = p[:left]
		b.truncated = true
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}
func Run(ctx context.Context, binary string, args ...string) ([]byte, int, bool) {
	// In particular, Raw may use a path found before /opt was remounted.
	if !trustedSmartctl(binary) {
		return nil, -1, false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var output boundedOutput
	command := exec.CommandContext(ctx, binary, args...)
	command.Stdout = &output
	command.Stderr = io.Discard
	err := command.Run()
	exit := 0
	if err != nil {
		exit = -1
		var status *exec.ExitError
		if errors.As(err, &status) {
			exit = status.ExitCode()
		}
	}
	return output.Bytes(), exit, output.truncated
}

var accessType = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_,+./:-]{0,79}$`)
var sataDevice = regexp.MustCompile(`^sata[0-9]+$`)
var nvmeDevice = regexp.MustCompile(`^(nvme[0-9]+)(?:n[0-9]+)?$`)

func validDevice(d device) bool {
	if runtime.GOOS == "windows" {
		return validWindowsDisk(d.Name) && accessType.MatchString(d.Type)
	}
	if runtime.GOOS == "darwin" && strings.HasPrefix(d.Name, "IOService:/") {
		path := strings.TrimPrefix(d.Name, "IOService:")
		return len(d.Name) < 256 && filepath.Clean(path) == path &&
			!strings.ContainsAny(path, "\x00\r\n") && accessType.MatchString(d.Type)
	}
	clean := filepath.Clean(d.Name)
	return strings.HasPrefix(clean, "/dev/") && clean == d.Name && len(clean) < 256 && !strings.ContainsAny(clean, "\x00\r\n") && accessType.MatchString(d.Type)
}
func (c *Collector) runner() Runner {
	if c.Run != nil {
		return c.Run
	}
	return Run
}
func (c *Collector) Refresh(ctx context.Context) diskhealth.Snapshot {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	return c.refresh(ctx, true)
}

// ResetSamples starts a newly authorized collection generation. Discovery and
// backend metadata remain cached, but observations from the prior policy must
// not be published as if they were collected under the new policy.
func (c *Collector) ResetSamples() {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.entries = nil
}

func (c *Collector) Poll(ctx context.Context) diskhealth.Snapshot {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	return c.refresh(ctx, false)
}

func (c *Collector) refresh(ctx context.Context, force bool) diskhealth.Snapshot {
	c.sequence++
	configData, _ := json.Marshal(c.config())
	configHash := sha256.Sum256(configData)
	snapshot := diskhealth.Snapshot{CollectionSequence: c.sequence, SamplingVersion: hex.EncodeToString(configHash[:]), Backend: "smartctl", Status: "unavailable", SampledAt: c.now().UTC(), Disks: []diskhealth.Disk{}}
	if ctx.Err() != nil {
		snapshot.Code = "cancelled"
		return snapshot
	}
	if !Supported() && c.Run == nil {
		snapshot.Code = "platform_unsupported"
		return snapshot
	}
	paths := c.smartctlPaths()
	run := c.runner()
	binary := c.binary
	if force || !c.now().Before(c.discoverAt) || !slices.Contains(paths, binary) || !c.validBackend(binary) {
		var line, code string
		binary, line, code = c.selectSmartctl(ctx, paths)
		snapshot.Backend = binary
		if code != "" {
			snapshot.Code = code
			return snapshot
		}
		var scan struct {
			Devices []device `json:"devices"`
		}
		if runtime.GOOS == "windows" && c.Run == nil {
			// Windows smartctl --scan opens PhysicalDrive with read/write
			// access before checking power. Use query-only discovery instead.
			var err error
			scan.Devices, err = windowsDisks(ctx)
			if err != nil {
				snapshot.Code = "discovery_failed"
				return snapshot
			}
		} else {
			// Avoid scan-open. Backend opening/bridges may still affect power state.
			data, exit, truncated := run(ctx, binary, "--json=v", "--scan")
			if truncated || exit != 0 || json.Unmarshal(data, &scan) != nil {
				snapshot.Code = "discovery_failed"
				return snapshot
			}
		}
		// Synology names real disks sataN; upstream smartctl --scan does not list
		// these aliases. Enumerate actual block nodes, never guessed client paths.
		if runtime.GOOS == "linux" && c.Run == nil {
			paths, _ := filepath.Glob("/sys/block/sata[0-9]*")
			for _, path := range paths {
				name := filepath.Base(path)
				if !sataDevice.MatchString(name) {
					continue
				}
				node := "/dev/" + name
				info, err := os.Stat(node)
				if err == nil && info.Mode()&os.ModeDevice != 0 {
					scan.Devices = append(scan.Devices, device{Name: node, Type: "sat", Protocol: "ATA"})
				}
			}
		}
		if binary != c.binary || line != c.version {
			c.entries = nil
		}
		c.guard = backendPowerGuard(line)
		c.scan = scan.Devices
		c.version = line
		c.discoverAt = c.now().Add(10 * time.Minute)
	}
	snapshot.Backend = binary
	snapshot.Version = c.version
	discovered := make(map[string]device)
	snapshot.Status = "ok"
	seenPaths := map[string]bool{}
	if c.entries == nil {
		c.entries = map[string]*sampleState{}
	}
	for _, d := range c.scan {
		if ctx.Err() != nil {
			snapshot.Status = "partial"
			snapshot.Code = "cancelled"
			break
		}
		if !validDevice(d) {
			snapshot.Status = "partial"
			continue
		}
		// Recheck even on cached scans: a device node can be reused between
		// discoveries. Excluded disks must not use a sample slot or trigger I/O.
		if c.virtualDisk(d) {
			delete(c.entries, controllerKey(d))
			continue
		}
		// Controller-wide health must not accidentally become namespace-only
		// just because scan returned a namespace path first.
		if runtime.GOOS != "windows" && !c.nativeDarwin() && strings.EqualFold(d.Protocol, "NVMe") {
			controller := strings.TrimPrefix(controllerKey(d), "nvme:")
			node := "/dev/" + controller
			if c.Run == nil {
				info, err := os.Stat(node)
				if err != nil || info.Mode()&os.ModeDevice == 0 {
					snapshot.Status = "partial"
					continue
				}
			}
			d.Name, d.Type = node, "nvme"
		}
		key := controllerKey(d)
		if seenPaths[key] {
			continue
		}
		if len(seenPaths) >= diskhealth.MaxDevices {
			snapshot.Truncated = true
			break
		}
		seenPaths[key] = true
		state := c.entries[key]
		if state == nil {
			state = &sampleState{}
			c.entries[key] = state
		}
		now := c.now()
		if runtime.GOOS != "windows" && !c.nativeDarwin() && strings.EqualFold(d.Protocol, "NVMe") {
			serial, err := c.read("/sys/class/nvme/" + strings.TrimPrefix(key, "nvme:") + "/serial")
			if err == nil {
				marker := strings.TrimSpace(string(serial))
				if state.kernelIdentity != "" && marker != state.kernelIdentity {
					state = &sampleState{}
					c.entries[key] = state
				}
				state.kernelIdentity = marker
			}
		}
		if !force && now.Before(state.next) {
			if state.disk.ID != "" {
				cached := state.view(now)
				discovered[cached.ID] = d
				snapshot.Disks = append(snapshot.Disks, cached)
				if cached.Status != "ok" {
					snapshot.Status = "partial"
				}
			}
			continue
		}
		if !readOnlyProtocol(d) {
			parsed, _ := Parse([]byte(`{}`), d.Name, d.Type, d.Protocol, 0)
			parsed.Status, parsed.Code = "unsupported", "protocol_unsupported"
			snapshot.Disks = append(snapshot.Disks, parsed)
			discovered[parsed.ID] = d
			snapshot.Status = "partial"
			continue
		}
		if power := c.power(d); power != "active" {
			if power == "virtual" {
				delete(c.entries, key)
				delete(seenPaths, key)
				continue
			}
			parsed, _ := Parse([]byte(`{}`), d.Name, d.Type, d.Protocol, 0)
			parsed.Status = "unknown"
			parsed.Code = "power_state_unavailable"
			if power == "suspended" {
				parsed.Status = "sleeping"
				parsed.Code = "standby"
			}
			if runtime.GOOS == "windows" {
				parsed.Media = c.media(d)
				state.disk = parsed
				state.next = now.Add(c.config().HDDTemperature)
			}
			discovered[parsed.ID] = d
			snapshot.Disks = append(snapshot.Disks, parsed)
			snapshot.Status = "partial"
			continue
		}
		media := c.media(d)
		if !strings.EqualFold(d.Protocol, "NVMe") && !backendPowerGuard(c.version) {
			parsed, _ := Parse([]byte(`{}`), d.Name, d.Type, d.Protocol, 0)
			parsed.Status, parsed.Code = "unsupported", "power_guard_unsupported"
			snapshot.Disks = append(snapshot.Disks, parsed)
			discovered[parsed.ID] = d
			snapshot.Status = "partial"
			continue
		}
		full := force || state.disk.ID == "" || !now.Before(state.fullNext)
		interval := c.interval(d, media, state, now)
		if !full && media == "nvme" {
			if temperature, ok := c.temperature(d); ok {
				state.disk.TemperatureSequence = snapshot.CollectionSequence
				state.disk.Metrics["temperature"] = metric(temperature, "°C", "hwmon.temp1_input")
				state.disk.TemperatureStatus = "ok"
				state.disk.TemperatureAt = &now
				interval = c.temperatureInterval(media, state, now)
				expires := now.Add(interval * 2)
				state.disk.TemperatureExpiresAt = &expires
				state.next = now.Add(interval)
				state.failures = 0
				cached := state.view(now)
				snapshot.Disks = append(snapshot.Disks, cached)
				discovered[cached.ID] = d
				continue
			}
		}
		args := []string{"--json=v", "-i", "-A", "-H"}
		if full && !c.nativeDarwin() {
			args = []string{"--json=v", "-a"}
		}
		if c.guard {
			args = append(args, "-n", "standby,3,5")
		}
		args = append(args, "-d", d.Type, d.Name)
		data, status, large := run(ctx, binary, args...)
		parsed, err := Parse(data, d.Name, d.Type, d.Protocol, status)
		if err != nil || large {
			parsed, _ = Parse([]byte(`{}`), d.Name, d.Type, d.Protocol, status)
			parsed.Status = "error"
			parsed.Code = "invalid_output"
			parsed.Health = "unknown"
		}
		if ctx.Err() != nil {
			parsed.Status = "error"
			parsed.Code = "timeout"
		}
		if status == 5 && !strings.EqualFold(d.Protocol, "NVMe") {
			parsed.Status = "unknown"
			parsed.Code = "power_state_unavailable"
			parsed.Health = "unknown"
		}
		parsed.Media = media
		if parsed.Status == "ok" {
			if state.disk.ID != "" && state.disk.ID != parsed.ID {
				state.fullNext = time.Time{}
				parsed.SampledAt = nil
				parsed.ExpiresAt = nil
				state.disk = parsed
				state.next = now
				discovered[parsed.ID] = d
				snapshot.Disks = append(snapshot.Disks, parsed)
				continue
			}
			temperatureValid := parsed.Metrics["temperature"].Value != nil && parsed.Metrics["temperature"].Status == "ok"
			if !full && state.disk.ID == parsed.ID {
				// Full/error/self-test fields retain their original timestamps.
				for key, value := range parsed.Metrics {
					if value.Value != nil {
						state.disk.Metrics[key] = value
					}
				}
				state.disk.Sensors = parsed.Sensors
				health, status, code := parsed.Health, parsed.Status, parsed.Code
				parsed = state.disk
				parsed.Health, parsed.Status, parsed.Code = health, status, code
			} else {
				parsed.FullMetrics = make(map[string]diskhealth.Value, len(parsed.Metrics))
				for key, value := range parsed.Metrics {
					parsed.FullMetrics[key] = value
				}
				parsed.FullHealth = parsed.Health
				parsed.FullSequence = snapshot.CollectionSequence
				parsed.SampledAt = &now
				state.fullNext = now.Add(c.fullInterval(media))
				parsed.ExpiresAt = &state.fullNext
			}
			if temperatureValid {
				parsed.TemperatureSequence = snapshot.CollectionSequence
				parsed.TemperatureAt = &now
				parsed.TemperatureStatus = "ok"
			} else {
				parsed.TemperatureStatus = "unavailable"
				parsed.TemperatureExpiresAt = nil
			}
			state.disk = parsed
			interval = c.temperatureInterval(media, state, now)
			expires := now.Add(interval * 2)
			if temperatureValid {
				parsed.TemperatureExpiresAt = &expires
			}
			state.failures = 0
			state.next = now.Add(interval)
		} else {
			state.failures++
			delay := backoff(state.failures)
			if media == "hdd" || media == "unknown" {
				if delay < c.config().HDDTemperature {
					delay = c.config().HDDTemperature
				}
			}
			state.next = now.Add(delay)
			if state.disk.ID != "" {
				parsed.SampledAt = state.disk.SampledAt
			}
		}
		state.disk = parsed
		if _, exists := discovered[parsed.ID]; exists {
			continue
		}
		discovered[parsed.ID] = d
		snapshot.Disks = append(snapshot.Disks, parsed)
		if parsed.Status != "ok" {
			snapshot.Status = "partial"
		}
	}
	// A complete scan retires samples for disappeared or excluded disks.
	if !snapshot.Truncated && ctx.Err() == nil {
		for key := range c.entries {
			if !seenPaths[key] {
				delete(c.entries, key)
			}
		}
	}
	c.devices = discovered
	c.binary = binary
	return snapshot
}

func (c *Collector) Raw(ctx context.Context, id string) diskhealth.RawResponse {
	response := diskhealth.RawResponse{Code: "device_unavailable"}
	if !diskhealth.ValidID(id) {
		response.Code = "invalid_device"
		return response
	}
	// Resolve the ID after waiting for any in-flight discovery. It may have
	// dropped this disk or replaced its device node.
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if ctx.Err() != nil {
		response.Code = "cancelled"
		return response
	}
	d, ok := c.devices[id]
	if !ok || !validDevice(d) {
		return response
	}
	retire := func() {
		delete(c.devices, id)
		delete(c.entries, controllerKey(d))
	}
	if c.virtualDisk(d) {
		retire()
		return response
	}
	if !readOnlyProtocol(d) {
		response.Code = "protocol_unsupported"
		return response
	}
	if power := c.power(d); power != "active" {
		if power == "virtual" {
			retire()
			return response
		}
		response.Code = "power_state_unavailable"
		if power == "suspended" {
			response.Code = "standby"
		}
		return response
	}
	if !c.guard && !strings.EqualFold(d.Protocol, "NVMe") {
		response.Code = "power_guard_unsupported"
		return response
	}
	args := []string{"--json=ov", "-a"}
	if c.nativeDarwin() {
		// Apple's NVMe interface can return a health page even when the
		// optional error and self-test logs are unavailable.
		args = []string{"--json=ov", "-i", "-A", "-H"}
	}
	if c.guard {
		args = append(args, "-n", "standby,3,5")
	}
	args = append(args, "-d", d.Type, d.Name)
	data, status, large := c.runner()(ctx, c.binary, args...)
	observed, err := Parse(data, d.Name, d.Type, d.Protocol, status)
	if err != nil || large {
		return response
	}
	if observed.Status == "sleeping" {
		response.Code = "standby"
		return response
	}
	if status == 5 && !strings.EqualFold(d.Protocol, "NVMe") {
		response.Code = "power_state_unavailable"
		return response
	}
	if observed.ID != id {
		return response
	}
	if status < 0 || status&7 != 0 {
		response.Code = "collection_failed"
		return response
	}
	var original struct {
		Smartctl struct {
			Output []string `json:"output"`
		} `json:"smartctl"`
	}
	if json.Unmarshal(data, &original) != nil || original.Smartctl.Output == nil {
		response.Code = "raw_unsupported"
		return response
	}
	response.Code = ""
	response.Text = strings.Join(original.Smartctl.Output, "\n") + "\n"
	response.ExitStatus = status

	return response
}

func (c *Collector) nativeDarwin() bool {
	return runtime.GOOS == "darwin" && c.Run == nil
}

func (c *Collector) power(d device) string {
	if c.powerState != nil {
		return c.powerState(d)
	}
	if runtime.GOOS == "windows" {
		return windowsDiskPower(d.Name)
	}
	if c.nativeDarwin() {
		// Query only native NVMe services reported by smartctl's IOKit scan.
		// Other media lack a proven power guard on this platform.
		if d.Type == "nvme" && strings.EqualFold(d.Protocol, "NVMe") && strings.HasPrefix(d.Name, "IOService:/") {
			return "active"
		}
		return "unknown"
	}
	if !strings.EqualFold(d.Protocol, "NVMe") && !strings.HasPrefix(d.Type, "nvme") {
		return "active"
	}
	match := nvmeDevice.FindStringSubmatch(filepath.Base(d.Name))
	if match == nil {
		return "unknown"
	}
	data, err := os.ReadFile("/sys/class/nvme/" + match[1] + "/device/power/runtime_status")
	if err != nil {
		return "unknown"
	}
	state := strings.TrimSpace(string(data))
	if state == "active" || state == "suspended" {
		return state
	}
	return "unknown"
}
