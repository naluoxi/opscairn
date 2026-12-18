package smartcollector

import (
	"context"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
)

func (c *Collector) smartctlPaths() []string {
	system, err := findSmartctl()
	if c.Run != nil && runtime.GOOS == "darwin" {
		system, err = exec.LookPath("smartctl")
	}
	var paths []string
	if err == nil {
		paths = append(paths, system)
	}
	if runtime.GOOS == "linux" && c.Run == nil {
		for _, binary := range []string{"/opt/sbin/smartctl", "/opt/bin/smartctl"} {
			if binary != system {
				paths = append(paths, binary)
			}
		}
	}
	return paths
}

func (c *Collector) validBackend(path string) bool {
	return c.Run != nil || trustedSmartctl(path)
}

var jsonVersion = regexp.MustCompile(`smartctl (?:[7-9]|[1-9][0-9]+)\.`)

// Prefer the first backend with standby protection. Keep JSON-capable
// versions before 7.3 as a fallback for NVMe only.
func (c *Collector) selectSmartctl(ctx context.Context, paths []string) (binary, version, code string) {
	run := c.runner()
	binary, code = "smartctl", "backend_missing"
	for _, candidate := range paths {
		if ctx.Err() != nil {
			return binary, "", "cancelled"
		}
		// Leave the NAS volume untouched when the system binary is sufficient.
		if !c.validBackend(candidate) {
			continue
		}
		if code == "backend_missing" {
			binary, code = candidate, "backend_unavailable"
		}
		output, status, truncated := run(ctx, candidate, "--version")
		line, _, _ := strings.Cut(string(output), "\n")
		if status != 0 || truncated || len(line) > 256 {
			continue
		}
		if !jsonVersion.MatchString(line) {
			if code == "backend_unavailable" {
				binary, code = candidate, "json_unsupported"
			}
			continue
		}
		if backendPowerGuard(line) {
			return candidate, line, ""
		}
		if code != "" {
			binary, version, code = candidate, line, ""
		}
	}
	return binary, version, code
}
