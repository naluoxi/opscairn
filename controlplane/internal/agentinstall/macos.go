package agentinstall

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"net/url"
	"strings"
)

const macOSScriptPath = "api/agent/install-macos.sh"

//go:embed assets/install-macos.sh
var macOSInstallerTemplate string

//go:embed assets/macos-launchdaemon.sh
var macOSDaemonTemplate string

func (s *Service) MacOSTargets() []Target {
	var targets []Target
	for _, target := range s.manifest.Targets {
		if target.OS == "darwin" && s.Available(target) {
			targets = append(targets, target)
		}
	}
	return targets
}

func (s *Service) MacOSScript(targets []Target) []byte {
	var cases strings.Builder
	for _, target := range targets {
		pattern := "x86_64"
		if target.Arch == "arm64" {
			pattern = "arm64"
		}
		fmt.Fprintf(&cases, "  %s) asset=%s; expected=%s; package_arch=%s ;;\n",
			pattern, shellQuote(target.Filename), shellQuote(target.SHA256), shellQuote(target.Arch))
	}
	return []byte(strings.NewReplacer(
		"# @INSTALL_OUTPUT@", installerOutput,
		"# @PACKAGE_DOWNLOAD@", packageDownload,
		"# @AGENT_BASE@", shellQuote(releaseBase(s.manifest.Version)),
		"# @MACOS_DAEMON@", macOSDaemonTemplate,
		"# @RELEASE_UPDATE@", releaseUpdateScript,
		"# @AGENT_TARGETS@", cases.String(),
		"# @AGENT_VERSION@", shellQuote(s.manifest.Version),
	).Replace(macOSInstallerTemplate))
}

func (s *Service) MacOSCommand(publicURL, token, caSHA256 string, targets []Target) string {
	return s.MacOSRecoveryCommand(publicURL, token, caSHA256, targets, "", false)
}

func (s *Service) MacOSRecoveryCommand(publicURL, token, caSHA256 string, targets []Target, oldID string, disableRemoteUpdate bool) string {
	args := " --endpoint " + shellQuote(s.settings.AgentEndpoint) + " --token " + shellQuote(token)
	if disableRemoteUpdate {
		args += " --disable-remote-update"
	}
	if oldID != "" {
		args += " --replace-agent " + shellQuote(oldID)
	}
	if caSHA256 != "" {
		args += " --ca-sha256 " + shellQuote(caSHA256)
	}
	if s.UsesReleaseScripts() {
		return s.shellCommand("install-macos.sh", "/bin/bash -p", publicURL, args)
	}
	return s.macOSPinnedCommand(publicURL, args, targets)
}

func (s *Service) macOSPinnedCommand(publicURL, args string, targets []Target) string {
	scriptURL, _ := url.JoinPath(publicURL, macOSScriptPath)
	digest := fmt.Sprintf("%x", sha256.Sum256(s.MacOSScript(targets)))
	protocols := "=https"
	if strings.HasPrefix(publicURL, "http://") {
		protocols = "=http,https"
		args = " --allow-http true" + args
	}
	return `installer=$(/usr/bin/mktemp /private/tmp/opscairn-macos.XXXXXXXX) && (trap '/bin/rm -f "$installer"' EXIT; ` +
		`if /usr/bin/curl --disable -fsSL --proto ` + shellQuote(protocols) + ` --proto-redir '=https' --tlsv1.2 --output "$installer" ` + shellQuote(scriptURL) +
		` && printf '%s  %s\n' ` + shellQuote(digest) + ` "$installer" | /usr/bin/shasum -a 256 -c --status; ` +
		`then /bin/bash -p "$installer" --server ` + shellQuote(publicURL) + args +
		`; else printf '%s\n' 'macOS Agent 安装脚本下载或 SHA-256 校验失败，未执行' 'macOS Agent installer download or SHA-256 verification failed. The installer was not run.' >&2; exit 1; fi)`
}
