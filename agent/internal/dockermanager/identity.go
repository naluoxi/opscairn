package dockermanager

import (
	"io"
	"os"
	"strings"

	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

// agentContainerID only recognizes matching Docker-managed mount roots. It does
// not infer identity from a container name, image, or configurable hostname.
// Custom runtimes/mount layouts remain unknown and produce no self warning.
func agentContainerID() string {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil || len(data) == 1<<20 {
		return ""
	}
	return containerIDFromMounts(string(data))
}

func containerIDFromMounts(data string) string {
	id := ""
	targets := map[string]bool{}
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		target := fields[4]
		if target != "/etc/hostname" && target != "/etc/hosts" && target != "/etc/resolv.conf" {
			continue
		}
		root := strings.Split(fields[3], "/")
		if len(root) < 3 || root[len(root)-3] != "containers" || root[len(root)-1] != strings.TrimPrefix(target, "/etc/") {
			continue
		}
		candidate := root[len(root)-2]
		if !dockermanagement.ValidID(candidate) {
			continue
		}
		if id != "" && id != candidate {
			return ""
		}
		id = candidate
		targets[target] = true
	}
	if len(targets) < 2 {
		return ""
	}
	return id
}
