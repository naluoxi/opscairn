package smartcollector

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/proto/diskhealth"
)

var (
	smartctlVersion = regexp.MustCompile(`smartctl ([0-9]+)\.([0-9]+)`)
	nvmeController  = regexp.MustCompile(`^nvme[0-9]+$`)
	nvmeNamespace   = regexp.MustCompile(`^n[0-9]+$`)
)

// Config contains engineering defaults, not manufacturer health thresholds.
type Config struct {
	HDDTemperature  time.Duration
	HDDFull         time.Duration
	SSDTemperature  time.Duration
	SSDIdle         time.Duration
	NVMeTemperature time.Duration
	NVMeIdle        time.Duration
	NVMeFast        time.Duration
	SSDFull         time.Duration
	IdleAfter       time.Duration
	HotCelsius      int
	CoolCelsius     int
	BusyPercent     float64
}

func DefaultConfig() Config {
	return Config{
		HDDTemperature:  10 * time.Minute,
		HDDFull:         24 * time.Hour,
		SSDTemperature:  time.Minute,
		SSDIdle:         5 * time.Minute,
		NVMeTemperature: 30 * time.Second,
		NVMeIdle:        120 * time.Second,
		NVMeFast:        10 * time.Second,
		SSDFull:         time.Hour,
		IdleAfter:       5 * time.Minute,
		HotCelsius:      60,
		CoolCelsius:     55,
		BusyPercent:     20,
	}
}

type sampleState struct {
	kernelIdentity string
	disk           diskhealth.Disk
	next           time.Time
	fullNext       time.Time
	failures       int
	lastStat       uint64
	lastObserved   time.Time
	idleSince      time.Time
	hot            bool
	busy           bool
}

func (c *Collector) config() Config {
	if c.Config.HDDTemperature == 0 {
		return DefaultConfig()
	}
	return c.Config
}
func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
func (c *Collector) read(path string) ([]byte, error) {
	if c.ReadFile != nil {
		return c.ReadFile(path)
	}
	return os.ReadFile(path)
}
func controllerKey(d device) string {
	if runtime.GOOS == "windows" {
		return d.Name
	}
	name := filepath.Base(d.Name)
	if strings.EqualFold(d.Protocol, "NVMe") {
		if match := nvmeDevice.FindStringSubmatch(name); match != nil {
			return "nvme:" + match[1]
		}
	}
	// Resolve symlink aliases before reads; never derive identity from user input.
	if path, err := filepath.EvalSymlinks(d.Name); err == nil {
		return d.Type + ":" + path
	}
	return d.Type + ":" + d.Name
}
func backendPowerGuard(version string) bool {
	match := smartctlVersion.FindStringSubmatch(version)
	if match == nil {
		return false
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	return major > 7 || major == 7 && minor >= 3
}
func (c *Collector) media(d device) string {
	if strings.EqualFold(d.Protocol, "NVMe") {
		return "nvme"
	}
	if runtime.GOOS == "windows" {
		return d.media
	}
	value, err := c.read("/sys/block/" + filepath.Base(d.Name) + "/queue/rotational")
	if err != nil {
		return "unknown"
	}
	switch strings.TrimSpace(string(value)) {
	case "0":
		return "ssd"
	case "1":
		return "hdd"
	}
	return "unknown"
}
func (c *Collector) fullInterval(media string) time.Duration {
	if media == "hdd" || media == "unknown" {
		return c.config().HDDFull
	}
	return c.config().SSDFull
}
func (s *sampleState) view(now time.Time) diskhealth.Disk {
	d := s.disk
	d.Stale = d.SampledAt == nil || d.ExpiresAt == nil || !now.Before(*d.ExpiresAt)
	return d
}
func backoff(failures int) time.Duration {
	if failures > 6 {
		failures = 6
	}
	if failures < 1 {
		failures = 1
	}
	return time.Duration(1<<uint(failures-1)) * 30 * time.Second
}
func (c *Collector) interval(d device, media string, state *sampleState, now time.Time) time.Duration {
	config := c.config()
	ticks, err := c.ioTicks(d)
	idle := false
	busy := false
	if err == nil {
		elapsed := now.Sub(state.lastObserved)
		if !state.lastObserved.IsZero() && elapsed > 0 && ticks >= state.lastStat {
			utilization := float64(ticks-state.lastStat) / float64(elapsed.Milliseconds()) * 100
			idle = ticks == state.lastStat
			busy = utilization >= config.BusyPercent
		}
		state.lastStat = ticks
		state.lastObserved = now
	}
	if idle && state.idleSince.IsZero() {
		state.idleSince = now
	}
	if !idle {
		state.idleSince = time.Time{}
	}
	state.busy = busy
	return c.temperatureInterval(media, state, now)
}

func (c *Collector) temperatureInterval(media string, state *sampleState, now time.Time) time.Duration {
	config := c.config()
	stableIdle := !state.idleSince.IsZero() && now.Sub(state.idleSince) >= config.IdleAfter
	if t := state.disk.Metrics["temperature"].Value; t != nil {
		value, _ := strconv.Atoi(*t)
		if value >= config.HotCelsius {
			state.hot = true
		} else if value <= config.CoolCelsius {
			state.hot = false
		}
	}
	switch media {
	case "nvme":
		if state.hot || state.busy {
			return config.NVMeFast
		}
		if stableIdle {
			return config.NVMeIdle
		}
		return config.NVMeTemperature
	case "ssd":
		if stableIdle {
			return config.SSDIdle
		}
		return config.SSDTemperature
	default:
		return config.HDDTemperature
	}
}

// NVMe hwmon performs a real Get Log Page. Read only composite temperature,
// not each sensor; full SMART sampling already returns all sensors together.
func (c *Collector) temperature(d device) (*string, bool) {
	if c.Temperature != nil {
		return c.Temperature(d)
	}
	name := strings.TrimPrefix(controllerKey(d), "nvme:")
	if runtime.GOOS == "windows" || !nvmeController.MatchString(name) {
		return nil, false
	}
	patterns := []string{
		"/sys/class/nvme/" + name + "/hwmon*/temp1_input",
		"/sys/class/nvme/" + name + "/device/hwmon/hwmon*/temp1_input",
	}
	for _, pattern := range patterns {
		paths, _ := filepath.Glob(pattern)
		for _, path := range paths {
			input, err := c.read(path)
			if err != nil {
				continue
			}
			value, err := strconv.ParseInt(strings.TrimSpace(string(input)), 10, 64)
			if err != nil || value < -100000 || value > 200000 {
				continue
			}
			out := fmt.Sprintf("%g", float64(value)/1000)
			return &out, true
		}
	}
	return nil, false
}

// Sum real namespace counters; no n1 assumption and no partition double-counting.
func (c *Collector) ioTicks(d device) (uint64, error) {
	if c.IOStats != nil {
		return c.IOStats(d)
	}
	if runtime.GOOS == "windows" {
		return 0, os.ErrNotExist
	}
	paths := []string{"/sys/block/" + filepath.Base(d.Name) + "/stat"}
	if strings.EqualFold(d.Protocol, "NVMe") {
		controller := strings.TrimPrefix(controllerKey(d), "nvme:")
		candidates, _ := filepath.Glob("/sys/class/block/" + controller + "n*/stat")
		paths = nil
		for _, path := range candidates {
			suffix, ok := strings.CutPrefix(filepath.Base(filepath.Dir(path)), controller)
			if ok && nvmeNamespace.MatchString(suffix) {
				paths = append(paths, path)
			}
		}
	}
	if len(paths) == 0 {
		return 0, os.ErrNotExist
	}
	var ticks uint64
	for _, path := range paths {
		data, err := c.read(path)
		fields := strings.Fields(string(data))
		if err != nil || len(fields) < 10 {
			return 0, os.ErrNotExist
		}
		count, err := strconv.ParseUint(fields[9], 10, 64)
		if err != nil {
			return 0, err
		}
		ticks += count
	}
	return ticks, nil
}

// These RAID bridges carry pass-through via volume sector writes. They are not
// safe for this read-only collector, even when the requested SMART action is read.
func readOnlyProtocol(d device) bool {
	for _, prefix := range []string{"jmb39", "jms56", "intelliprop"} {
		if strings.HasPrefix(d.Type, prefix) {
			return false
		}
	}
	return strings.EqualFold(d.Protocol, "ATA") || strings.EqualFold(d.Protocol, "NVMe")
}
