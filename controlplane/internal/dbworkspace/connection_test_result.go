package dbworkspace

import (
	"regexp"
	"strings"
)

type ConnectionTest struct {
	OK            bool   `json:"ok"`
	ServerVersion string `json:"server_version,omitempty"`
}

// Expose a release number, not the full server banner or a vendor-provided URL.
var serverRelease = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)*(?:(?:alpha|beta|rc)[0-9]+|devel)?)(?:$|[-+ (])`)

func publicServerVersion(raw string) string {
	if len(raw) > 128 {
		return ""
	}
	raw = strings.TrimSpace(raw)
	if rest, found := strings.CutPrefix(raw, "5.5.5-"); found && strings.Contains(strings.ToLower(rest), "-mariadb") {
		raw = rest
	}
	if match := serverRelease.FindStringSubmatch(raw); match != nil {
		return match[1]
	}
	return ""
}
