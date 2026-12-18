package agentinstall

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestReleaseUpdates(t *testing.T) {
	for _, test := range []struct {
		candidate, current string
		want               UpdateAction
	}{
		{"v0.1.1", "v0.1.0", Upgrade},
		{"v1.10.0", "v1.9.9", Upgrade},
		{"v0.1.1-rc.1", "v0.1.0", Upgrade},
		{"v0.1.1-rc.2", "v0.1.1-rc.1", Upgrade},
		{"v0.1.1-rc.10", "v0.1.1-rc.2", Upgrade},
		{"v0.1.1", "v0.1.1-rc.2", Upgrade},
		{"v0.1.1-rc.1", "v0.1.1", Downgrade},
		{"v0.1.0", "v0.1.1-rc.1", Downgrade},
		{"v0.1.1-rc.2", "v0.1.1-rc.10", Downgrade},
		{"v0.1.0", "v0.1.0", Reinstall},
		{"v0.1.1-rc.2", "v0.1.1-rc.2", Reinstall},
		{"v0.1.1-rc.100000000000000000000", "v0.1.1-rc.99999999999999999999", Upgrade},
		{"v0.0.1-dev-123456abcdef", "v0.1.0", ""},
		{"v1.0.0", "v0.0.1-dev-123456abcdef", ""},
		{"v1.0.0", "linux/amd64", ""},
		{"v1.0.0", "", ""},
		{"v1.0.0", "v00.1.1", ""},
		{"v1.0.0-rc.01", "v0.1.0", ""},
		{"v1.0.0-RC.1", "v0.1.0", ""},
		{"v1.0.0-rc", "v0.1.0", ""},
		{"v1.0.0-rc.1+build", "v0.1.0", ""},
	} {
		t.Run(fmt.Sprintf("%s/%s", test.candidate, test.current), func(t *testing.T) {
			action := releaseAction(test.candidate, test.current)
			if action != test.want {
				t.Fatalf("action = %q, want %q", action, test.want)
			}
			for _, force := range []bool{false, true} {
				want := test.want == Upgrade || (force && test.want != "")
				if action.Allows(force) != want {
					t.Fatalf("unexpected force=%t policy for %q", force, action)
				}
				cmd := exec.Command("bash", "-euc", releaseUpdateScript+"\nallows_release_update \"$@\"", "test",
					test.candidate, test.current, strconv.FormatBool(force))
				err := cmd.Run()
				var exit *exec.ExitError
				if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
					t.Fatal(err)
				}
				if (err == nil) != want {
					t.Fatalf("shell policy disagrees with force=%t, want %t", force, want)
				}
			}
		})
	}
}

func TestUpdateCommandBindsPackageAndAgent(t *testing.T) {
	dir := t.TempDir()
	target := Target{OS: "linux", Arch: "amd64", Filename: "agent.tar.gz", Size: 3,
		SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}
	s := &Service{
		settings: config.Enrollment{ArtifactsDir: dir},
		manifest: Manifest{Version: "v0.1.1", Targets: []Target{target}},
	}
	if err := os.WriteFile(dir+"/agent.tar.gz", []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := "a39c4786-b81e-466c-8133-3c3a69f8d46d"
	command, err := s.UpdateCommand("https://panel.example", id, "v0.1.0", "linux", "amd64", "linux-systemd", false)
	if err != nil || !strings.Contains(command, "--update-agent '"+id+"' --update-from 'v0.1.0' --update-arch 'amd64'") ||
		!strings.Contains(command, "sha256sum --check") || strings.Contains(command, "--token") || strings.Contains(command, "--force") {
		t.Fatal("expected pinned command scoped to the existing identity and platform", err)
	}
	if cmd, err := s.UpdateCommandWithOptions("https://panel.example", id, "v0.1.0", "linux", "amd64", "linux-systemd", false, true); err != nil || !strings.Contains(cmd, " --disable-remote-update") {
		t.Fatal("update ignored the remote update option", err)
	}
	if _, action := s.UpdateTarget("v0.1.0", "linux", "arm64"); action != "" {
		t.Fatal("matched a different architecture")
	}
	if _, action := s.UpdateTarget("v0.1.0", "darwin", "amd64"); action != "" {
		t.Fatal("matched a different OS")
	}
	command, err = s.UpdateCommand("https://panel.example", id, "v0.1.0", "linux", "amd64", "", false)
	if err != nil || !strings.Contains(command, "--update-mode linux-systemd") || strings.Contains(command, "--force") {
		t.Fatal("expected systemd-only manual upgrade", err)
	}
	if _, err := s.UpdateCommand("https://panel.example", id, "v0.1.0", "linux", "amd64", "", true); err == nil {
		t.Fatal("offered scripted update for an unknown installation method")
	}
	for _, current := range []string{"v0.1.1", "v0.1.2-rc.1"} {
		if _, err := s.UpdateCommand("https://panel.example", id, current, "linux", "amd64", "linux-systemd", false); err == nil {
			t.Fatal("issued a reinstall or downgrade without force")
		}
		command, err := s.UpdateCommand("https://panel.example", id, current, "linux", "amd64", "linux-systemd", true)
		if err != nil || !strings.Contains(command, "--force") || !strings.Contains(command, "--update-from '"+current+"'") {
			t.Fatal("expected a forced update bound to the installed version", err)
		}
	}
	if err := os.WriteFile(dir+"/agent.tar.gz", []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateCommand("https://panel.example", id, "v0.1.0", "linux", "amd64", "linux-systemd", true); err == nil {
		t.Fatal("generated root command for a tampered package")
	}
}

func TestRemoteUpdatePolicyInManualCommands(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/agent", []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	const id = "a39c4786-b81e-466c-8133-3c3a69f8d46d"
	for _, tc := range []struct {
		platform, method, flag, mode string
	}{
		{"darwin", "darwin-launchd", "--disable-remote-update", "--update-mode 'darwin-launchd'"},
		{"darwin", "darwin-launchdaemon", "--disable-remote-update", "--update-mode 'darwin-launchdaemon'"},
		{"windows", "", "-DisableRemoteUpdate", "-ExpectedAgentId '" + id + "'"},
		{"windows", "windows-service", "-DisableRemoteUpdate", "-ExpectedAgentId '" + id + "'"},
	} {
		t.Run(tc.platform+"/"+tc.method, func(t *testing.T) {
			target := Target{OS: tc.platform, Arch: "arm64", Filename: "agent", Size: 3,
				SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}
			s := &Service{
				settings: config.Enrollment{ArtifactsDir: dir},
				manifest: Manifest{Version: "v1.0.1", Targets: []Target{target}},
			}
			for _, disabled := range []bool{false, true} {
				cmd, err := s.UpdateCommandWithOptions("https://panel.example", id, "v1.0.0", tc.platform, target.Arch, tc.method, false, disabled)
				if err != nil || !strings.Contains(cmd, tc.mode) || strings.Contains(cmd, tc.flag) != disabled ||
					strings.Contains(cmd, "--enable-remote-update") || strings.Contains(cmd, "-EnableRemoteUpdate") {
					t.Fatalf("manual update lost the installation mode or local preference (disabled=%t): %v", disabled, err)
				}
			}
		})
	}
}

func TestManagedLinuxUpdateMethods(t *testing.T) {
	for _, method := range []string{"linux-systemd", "linux-sysvinit", "linux-busybox-init", "linux-procd", "linux-openrc"} {
		if !SupportsUpdateCommand(Target{OS: "linux"}, method) || SupportsUpdateCommand(Target{OS: "windows"}, method) {
			t.Fatalf("invalid update platform for %s", method)
		}
	}
	for _, method := range []string{"", "linux-runit", "manual"} {
		if SupportsUpdateCommand(Target{OS: "linux"}, method) {
			t.Fatalf("offered a managed update for %q", method)
		}
	}
}

func TestUnreportedLinuxMethodManualUpgrade(t *testing.T) {
	target := Target{OS: "linux"}
	for _, action := range []UpdateAction{Upgrade, Downgrade, Reinstall, ""} {
		for _, force := range []bool{false, true} {
			want := action == Upgrade && !force
			if SupportsManualUpdate(target, "", action, force) != want {
				t.Errorf("action %q force %v: want %v", action, force, want)
			}
		}
	}
	if SupportsManualUpdate(target, "manual", Upgrade, false) {
		t.Fatal("accepted an explicitly unsupported method")
	}
}

func TestLegacySystemdProperties(t *testing.T) {
	script, err := assets.ReadFile("assets/linux-services.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-eu", "-c", string(script)+`
init_kind=systemd
systemctl() {
  [[ "$#" == 4 && "$1" == show && "$2" == -p && "$4" == opscairn-agent.service ]] || return 1
  case "$3" in
    MainPID) echo MainPID=12590 ;;
    FragmentPath) echo FragmentPath=/etc/systemd/system/opscairn-agent.service ;;
    ExecStart) echo 'ExecStart={ path=/usr/local/lib/opscairn-agent/v1/opscairn-agent ; argv[]=test ; }' ;;
  esac
}
[[ "$(service_pid)" == 12590 ]]
[[ "$(systemd_property FragmentPath)" == /etc/systemd/system/opscairn-agent.service ]]
[[ "$(systemd_property ExecStart)" == '{ path=/usr/local/lib/opscairn-agent/v1/opscairn-agent ; argv[]=test ; }' ]]
systemctl() { echo Other=123; }
if service_pid; then exit 1; fi
systemctl() { echo MainPID=123; return 1; }
if service_pid; then exit 1; fi
systemctl() { printf 'MainPID=123\nMainPID=234\n'; }
if service_pid; then exit 1; fi
`)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("legacy systemctl: %v: %s", err, output)
	}
}

func TestSystemdOnlyUpgradeArguments(t *testing.T) {
	script, err := (&Service{}).Script()
	if err != nil {
		t.Fatal(err)
	}
	// Stop at URL validation so the installer never touches the host.
	body := strings.Replace(string(script), "\n  configure_linux_service\n", "\n  init_kind=$TEST_INIT\n", 1)
	for _, tc := range []struct {
		init, extra, want string
	}{
		{"openrc", "", "requires a standard systemd service"},
		{"systemd", "--force", "does not support --force"},
		{"systemd", "", "download URL must use HTTP or HTTPS"},
	} {
		args := []string{"-c", "id() { echo 0; }\nuname() { echo Linux; }\nexport -f id uname\n" + body, "install.sh",
			"--update-agent", "test", "--update-from", "v1.0.0", "--update-arch", "amd64", "--update-mode", "linux-systemd"}
		if tc.extra != "" {
			args = append(args, tc.extra)
		}
		cmd := exec.Command("bash", args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C", "TEST_INIT="+tc.init)
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), tc.want) {
			t.Fatalf("%s %s: %v: %s", tc.init, tc.extra, err, out)
		}
	}
}
