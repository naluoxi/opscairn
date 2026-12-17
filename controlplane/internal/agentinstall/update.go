package agentinstall

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

type UpdateAction string

const (
	Upgrade   UpdateAction = "upgrade"
	Reinstall UpdateAction = "reinstall"
	Downgrade UpdateAction = "downgrade"
)

func (a UpdateAction) Allows(force bool) bool {
	return a == Upgrade || (force && (a == Reinstall || a == Downgrade))
}

var releasePattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-rc\.(0|[1-9][0-9]*))?$`)

func releaseAction(candidate, current string) UpdateAction {
	a, b := releasePattern.FindStringSubmatch(candidate), releasePattern.FindStringSubmatch(current)
	if a == nil || b == nil {
		return ""
	}
	for i := 1; i < len(a); i++ {
		x, y := a[i], b[i]
		switch {
		case x == y:
			continue
		case x == "": // Only the RC number can be absent. A final release follows every RC.
			return Upgrade
		case y == "":
			return Downgrade
		case len(x) > len(y) || (len(x) == len(y) && x > y):
			return Upgrade
		default:
			return Downgrade
		}
	}
	return Reinstall
}

// UpdateTarget matches the deployed Agent's OS and architecture to a local
// package from the trusted manifest. Unknown and development versions opt out.
func (s *Service) UpdateTarget(current, os, arch string) (Target, UpdateAction) {
	if s == nil {
		return Target{}, ""
	}
	action := releaseAction(s.manifest.Version, current)
	if action == "" {
		return Target{}, ""
	}
	for _, target := range s.manifest.Targets {
		if target.OS == os && target.Arch == arch && s.Available(target) {
			return target, action
		}
	}
	return Target{}, ""
}

func SupportsUpdateCommand(target Target, method string) bool {
	if target.OS == "darwin" {
		return method == "darwin-launchd" || method == "darwin-launchdaemon"
	}
	// Released Windows service builds did not report an install method.
	// The updater must identify the exact service and identity on the host.
	if target.OS == "windows" {
		return method == "" || method == "windows-service"
	}
	if target.OS != "linux" {
		return false
	}
	switch method {
	case "linux-systemd", "linux-sysvinit", "linux-busybox-init", "linux-procd", "linux-openrc":
		return true
	default:
		return false
	}
}

func SupportsManualUpdate(target Target, method string, action UpdateAction, force bool) bool {
	if !action.Allows(force) {
		return false
	}
	// Older Agents on systemd < 232 reported no method. Only offer a
	// forward update whose installer verifies the running systemd unit.
	if target.OS == "linux" && method == "" {
		return action == Upgrade && !force
	}
	return SupportsUpdateCommand(target, method)
}

func (s *Service) UpdateCommand(publicURL, agentID, current, os, arch, method string, force bool) (string, error) {
	return s.UpdateCommandWithOptions(publicURL, agentID, current, os, arch, method, force, false)
}

func (s *Service) UpdateCommandWithOptions(publicURL, agentID, current, os, arch, method string, force, disableRemoteUpdate bool) (string, error) {
	id, err := uuid.Parse(agentID)
	target, action := s.UpdateTarget(current, os, arch)
	if err != nil || id == uuid.Nil || id.String() != agentID || !SupportsManualUpdate(target, method, action, force) {
		return "", ErrUnavailable
	}
	file, _, err := s.OpenArtifact(target.Filename)
	if err != nil {
		return "", fmt.Errorf("校验 Agent 更新包: %w", err)
	}
	_ = file.Close()
	if target.OS == "windows" {
		return windowsUpdateCommand(publicURL, agentID, current, s.manifest.Version, target, force, disableRemoteUpdate)
	}
	scriptURL, err := url.JoinPath(publicURL, "api/agent/install.sh")
	if err != nil {
		return "", err
	}
	updateArgs := " --update-agent " + shellQuote(agentID) +
		" --update-from " + shellQuote(current) + " --update-arch " + shellQuote(target.Arch)
	if disableRemoteUpdate {
		updateArgs += " --disable-remote-update"
	}
	if force {
		updateArgs += " --force"
	}
	if target.OS == "darwin" {
		return s.macOSPinnedCommand(publicURL, updateArgs+" --update-mode "+shellQuote(method), s.MacOSTargets()), nil
	}
	arguments := "--server " + shellQuote(publicURL) + updateArgs
	if method == "" {
		arguments += " --update-mode linux-systemd"
	}
	httpDownload := strings.HasPrefix(publicURL, "http://")
	return s.pinnedScriptCommand(scriptURL, arguments, httpDownload, "Agent 更新脚本下载或 SHA-256 校验失败，未执行 / Agent update script download or SHA-256 verification failed. The script was not run."), nil
}
