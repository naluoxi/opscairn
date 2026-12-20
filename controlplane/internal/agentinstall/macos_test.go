package agentinstall

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestMacOSInstallerPinsScriptAndBothPackageArchitectures(t *testing.T) {
	s := &Service{settings: config.Enrollment{AgentEndpoint: "panel.example:9091"}, manifest: Manifest{Version: "v1.2.3"}}
	arm := strings.Repeat("a", 64)
	intel := strings.Repeat("b", 64)
	anchor := strings.Repeat("c", 64)
	targets := []Target{
		{OS: "darwin", Arch: "arm64", Filename: "arm.tar.gz", SHA256: arm},
		{OS: "darwin", Arch: "amd64", Filename: "intel.tar.gz", SHA256: intel},
	}
	script := string(s.MacOSScript(targets))
	for _, want := range []string{
		"arm64) asset='arm.tar.gz'; expected='" + arm + "'; package_arch='arm64'",
		"x86_64) asset='intel.tar.gz'; expected='" + intel + "'; package_arch='amd64'",
		"version='v1.2.3'",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("installer lacks %q", want)
		}
	}
	for _, server := range []string{"http://panel.example", "https://panel.example"} {
		cmd := s.MacOSCommand(server, "fixture-token", anchor, targets)
		if !strings.Contains(cmd, "/v1.2.3/install-macos.sh' | /bin/bash -p -s -- --server ") ||
			!strings.Contains(cmd, "--ca-sha256 '"+anchor+"'") ||
			strings.Contains(cmd, "--allow-http") != strings.HasPrefix(server, "http:") {
			t.Errorf("unexpected release command: %s", cmd)
		}
	}
	s.manifest.Version = "v0.0.1-dev-fixture"
	script = string(s.MacOSScript(targets))
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
	command := s.MacOSCommand("http://panel.example/prefix", "fixture-token", anchor, targets)
	for _, want := range []string{
		"http://panel.example/prefix/api/agent/install-macos.sh",
		"--proto '=http,https'", "--proto-redir '=https'", "/usr/bin/shasum -a 256 -c --status",
		pin, "--allow-http true", "--ca-sha256 '" + anchor + "'",
	} {
		if !strings.Contains(command, want) {
			t.Errorf("HTTP command lacks %q", want)
		}
	}
	const oldID = "f7627100-850f-47ec-9471-dee621c8b9a1"
	recovery := s.MacOSRecoveryCommand("http://panel.example/prefix", "fixture-token", anchor, targets, oldID, true)
	if strings.Contains(command, "--disable-remote-update") || !strings.Contains(recovery, " --disable-remote-update") {
		t.Fatal("only the opted-out installation should disable remote updates")
	}
	if strings.Contains(command, "--replace-agent") ||
		!strings.Contains(recovery, "--replace-agent '"+oldID+"'") ||
		!strings.Contains(recovery, pin) || !strings.Contains(recovery, "--ca-sha256 '"+anchor+"'") {
		t.Fatal("recovery must explicitly bind the old ID and retain the script and CA pins")
	}
	https := s.MacOSCommand("https://panel.example", "fixture-token", "", targets)
	for _, unwanted := range []string{"sudo", "--allow-http", "--ca-sha256"} {
		if strings.Contains(https, unwanted) {
			t.Errorf("unexpected HTTPS command argument %q", unwanted)
		}
	}
	if !strings.Contains(https, pin) || !strings.Contains(https, "--proto '=https'") {
		t.Error("HTTPS command lacks the script pin or TLS boundary")
	}
}

func TestMacOSUpdateRequiresLaunchAgent(t *testing.T) {
	if !SupportsUpdateCommand(Target{OS: "darwin", Arch: "arm64"}, "darwin-launchd") ||
		!SupportsUpdateCommand(Target{OS: "darwin", Arch: "arm64"}, "darwin-launchdaemon") ||
		SupportsUpdateCommand(Target{OS: "darwin", Arch: "arm64"}, "linux-systemd") ||
		SupportsUpdateCommand(Target{OS: "linux", Arch: "arm64"}, "darwin-launchd") {
		t.Fatal("update command platform and service method must agree")
	}
}

func TestMacOSUpdateRejectsMismatchedExecutionModeBeforeSideEffects(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS != "darwin" {
		t.Skip("requires an ordinary macOS account")
	}
	s := &Service{manifest: Manifest{Version: "v1.2.3"}}
	targets := []Target{
		{OS: "darwin", Arch: "arm64", Filename: "arm.tar.gz", SHA256: strings.Repeat("a", 64)},
		{OS: "darwin", Arch: "amd64", Filename: "intel.tar.gz", SHA256: strings.Repeat("b", 64)},
	}
	cmd := exec.Command("/bin/bash", "-p", "-s", "--", "--server", "https://panel.invalid",
		"--update-mode", "darwin-launchdaemon", "--update-agent", "f7627100-850f-47ec-9471-dee621c8b9a1",
		"--update-from", "v1.2.2", "--update-arch", runtime.GOARCH)
	cmd.Env = append(os.Environ(), "LC_ALL=", "LC_MESSAGES=", "LANG=zh_CN.UTF-8")
	cmd.Stdin = bytes.NewReader(s.MacOSScript(targets))
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "更新命令与当前执行权限不匹配") {
		t.Fatalf("privileged mode gate returned %v: %s", err, out)
	}
}

func TestMacOSServiceAccountReadsHomeWithSpaces(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS plutil")
	}
	const home = "/Library/Application Support/OpsCairn Agent Acceptance/state"
	const fixture = `
daemon_account=_opscairn_agent_acceptance
dscl() {
  [ "$#" -eq 5 ] && [ "$1" = -plist ] && [ "$2" = . ] && [ "$3" = -read ] &&
    [ "$4" = /Users/_opscairn_agent_acceptance ] && [ "$5" = NFSHomeDirectory ] || return 1
  cat <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict><key>dsAttrTypeStandard:NFSHomeDirectory</key><array><string>` + home + `</string></array></dict>
</plist>
PLIST
}
account_field NFSHomeDirectory
`
	cmd := exec.Command("/bin/bash", "-p", "-s")
	cmd.Stdin = strings.NewReader("set -euo pipefail\n" + macOSDaemonTemplate + "\n" + fixture)
	output, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(output)) != home {
		t.Fatalf("structured home read returned %q: %v", output, err)
	}
}

func TestMacOSLegacyLabelMigration(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS plutil")
	}
	// Run the installer's plist edits in isolation, without registering a job.
	_, helpers, ok := strings.Cut(macOSInstallerTemplate, "select_job() {")
	helpers, _, end := strings.Cut(helpers, "\nselect_job \"$current_label\"")
	_, policy, start := strings.Cut(macOSInstallerTemplate, "apply_policy() {")
	policy, _, finish := strings.Cut(policy, "\ncleanup() {")
	if !ok || !end || !start || !finish {
		t.Fatal("missing launchd installation helpers")
	}
	const fixture = `
legacy_label=cn.naluoxi.opscairn-agent
current_label=io.github.naluoxi.opscairn.agent
domain=system
plist_dir=$PWD
work=$PWD
policy=$PWD/disabled
disabled=true
supports_update=true
launchctl() { return 1; }
path_present() { [ -e "$1" ] || [ -L "$1" ]; }
select_job "$legacy_label"
cat > "$plist" <<'PLIST'
<plist version="1.0"><dict>
<key>Label</key><string>cn.naluoxi.opscairn-agent</string>
<key>ProgramArguments</key><array><string>agent</string><string>-endpoint</string>
<string>localhost</string><string>-state</string><string>state</string></array>
</dict></plist>
PLIST
replace_agent=id
update_agent=
apply_policy
test "$label" = "$legacy_label"
test -f "$legacy_label.plist"
test ! -e "$current_label.plist"
replace_agent=
update_agent=id
apply_policy
test "$service" = "system/$current_label"
test ! -e "$legacy_label.plist"
test "$(plutil -extract Label raw -o - "$current_label.plist")" = "$current_label"
test "$(plutil -extract ProgramArguments.5 raw -o - "$plist")" = --disable-remote-update
`
	cmd := exec.Command("/bin/bash", "-p", "-s")
	cmd.Dir = t.TempDir()
	cmd.Stdin = strings.NewReader("set -eu\nselect_job() {" + helpers + "\napply_policy() {" + policy + fixture)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("legacy service migration: %v: %s", err, out)
	}
}
