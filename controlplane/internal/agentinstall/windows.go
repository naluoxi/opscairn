package agentinstall

import (
	"archive/zip"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

const windowsScriptPath = "api/agent/install-windows.ps1"
const windowsUpdateScriptPath = "api/agent/update-windows.ps1"

//go:embed assets/install-windows.ps1
var windowsInstallerTemplate string

//go:embed assets/update-windows.ps1
var windowsUpdater string

func WindowsUpdateScript() string { return windowsUpdater }

// WindowsTargets also checks the package layout. Older Windows packages did not
// include an installer, even when their manifest and executable were valid.
func (s *Service) WindowsTargets() []Target {
	var targets []Target
	for _, target := range s.manifest.Targets {
		if target.OS != "windows" || !s.Available(target) {
			continue
		}
		archive, err := zip.OpenReader(filepath.Join(s.settings.ArtifactsDir, target.Filename))
		if err != nil {
			continue
		}
		hasInstaller, hasAgent := false, false
		for _, entry := range archive.File {
			if !entry.Mode().IsRegular() {
				continue
			}
			hasInstaller = hasInstaller || entry.Name == "install-agent.ps1"
			hasAgent = hasAgent || entry.Name == "opscairn-agent.exe"
		}
		_ = archive.Close()
		if hasInstaller && hasAgent {
			targets = append(targets, target)
		}
	}
	return targets
}

func powerShellLiteral(value string) string {
	return "'" + strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’").Replace(value) + "'"
}

func WindowsScript(targets []Target) []byte {
	var amd64, arm64 string
	for _, target := range targets {
		switch target.Arch {
		case "amd64":
			amd64 = target.Filename
		case "arm64":
			arm64 = target.Filename
		}
	}
	return []byte(strings.NewReplacer("'@AGENT_AMD64@'", powerShellLiteral(amd64), "'@AGENT_ARM64@'", powerShellLiteral(arm64)).Replace(windowsInstallerTemplate))
}

// WindowsCommand keeps the token and pinned digests in the installer arguments.
// When delivery is not verified HTTPS, it checks the bootstrap's exact bytes
// in memory before constructing a script block.
func (s *Service) WindowsCommand(publicURL, token, caSHA256 string, targets []Target) string {
	return s.WindowsRecoveryCommand(publicURL, token, caSHA256, targets, "", false)
}

func (s *Service) WindowsRecoveryCommand(publicURL, token, caSHA256 string, targets []Target, oldID string, disableRemoteUpdate bool) string {
	scriptURL, _ := url.JoinPath(publicURL, windowsScriptPath)
	arguments := " -Server " + powerShellLiteral(publicURL) +
		" -Endpoint " + powerShellLiteral(s.settings.AgentEndpoint) +
		" -EnrollmentToken " + powerShellLiteral(token)
	if disableRemoteUpdate {
		arguments += " -DisableRemoteUpdate"
	}
	if oldID != "" {
		arguments += " -ReplaceAgentId " + powerShellLiteral(oldID)
	}
	for _, target := range targets {
		switch target.Arch {
		case "amd64":
			arguments += " -PackageSha256 " + powerShellLiteral(target.SHA256)
		case "arm64":
			arguments += " -Arm64PackageSha256 " + powerShellLiteral(target.SHA256)
		}
	}
	if caSHA256 == "" {
		return "& ([scriptblock]::Create((irm -UseBasicParsing -ErrorAction Stop -MaximumRedirection 0 -Uri " + powerShellLiteral(scriptURL) + ")))" + arguments
	}
	arguments += " -CaSha256 " + powerShellLiteral(caSHA256)
	return pinnedPowerShellCommand(scriptURL, arguments, WindowsScript(targets), "Agent installer SHA-256 mismatch. 安装脚本 SHA-256 校验失败，未执行。")
}

func windowsUpdateCommand(publicURL, id, current, next string, target Target, force, disableRemoteUpdate bool) (string, error) {
	scriptURL, err := url.JoinPath(publicURL, windowsUpdateScriptPath)
	if err != nil {
		return "", err
	}
	packageURL, err := url.JoinPath(publicURL, "api/agent/artifacts", target.Filename)
	if err != nil {
		return "", err
	}
	args := " -PackageUri " + powerShellLiteral(packageURL) +
		" -PackageSha256 " + powerShellLiteral(target.SHA256) +
		" -ExpectedAgentId " + powerShellLiteral(id) +
		" -FromVersion " + powerShellLiteral(current) +
		" -ToVersion " + powerShellLiteral(next) +
		" -Architecture " + powerShellLiteral(target.Arch)
	if disableRemoteUpdate {
		args += " -DisableRemoteUpdate"
	}
	if force {
		args += " -Force"
	}
	return pinnedPowerShellCommand(scriptURL, args, []byte(windowsUpdater), "Agent PowerShell script SHA-256 mismatch."), nil
}

func pinnedPowerShellCommand(scriptURL, arguments string, script []byte, mismatch string) string {
	digest := fmt.Sprintf("%x", sha256.Sum256(script))
	validation := []string{
		"param([string]$Uri, [string]$ScriptSha256)",
		"$ErrorActionPreference = 'Stop'",
		"$response = Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri $Uri",
		"$bytes = $response.RawContentStream.ToArray()",
		"$sha256 = [Security.Cryptography.SHA256]::Create()",
		"try { $actual = [BitConverter]::ToString($sha256.ComputeHash($bytes)).Replace('-', '') } finally { $sha256.Dispose() }",
		"if ($actual -ine $ScriptSha256) { throw " + powerShellLiteral(mismatch) + " }",
		"[scriptblock]::Create([Text.Encoding]::UTF8.GetString($bytes))",
	}
	// Windows consoles can paste the generated command as a single statement line.
	return "& (& { " + strings.Join(validation, "; ") + " } -Uri " + powerShellLiteral(scriptURL) +
		" -ScriptSha256 " + powerShellLiteral(digest) + ")" + arguments
}
