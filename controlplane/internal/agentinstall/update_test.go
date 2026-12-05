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
	if _, action := s.UpdateTarget("v0.1.0", "linux", "arm64"); action != "" {
		t.Fatal("matched a different architecture")
	}
	if _, action := s.UpdateTarget("v0.1.0", "darwin", "amd64"); action != "" {
		t.Fatal("matched a different OS")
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
