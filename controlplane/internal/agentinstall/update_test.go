package agentinstall

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestNewerRelease(t *testing.T) {
	for _, test := range []struct {
		candidate, current string
		want               bool
	}{
		{"v0.1.1", "v0.1.0", true},
		{"v1.10.0", "v1.9.9", true},
		{"v0.1.0", "v0.1.0", false},
		{"v0.0.9", "v0.1.0", false},
		{"v0.2.0-rc.1", "v0.1.0", false},
		{"v0.0.1-dev-123456abcdef", "v0.1.0", false},
		{"v1.0.0", "v0.0.1-dev-123456abcdef", false},
		{"v1.0.0", "v0.1.0-rc.1", false},
		{"v1.0.0", "linux/amd64", false},
		{"v1.0.0", "", false},
		{"v1.0.0", "v00.1.1", false},
	} {
		t.Run(fmt.Sprintf("%s/%s", test.candidate, test.current), func(t *testing.T) {
			if newerRelease(test.candidate, test.current) != test.want {
				t.Fatalf("want %t", test.want)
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
	command, err := s.UpdateCommand("https://panel.example", id, "v0.1.0", "linux", "amd64", "linux-systemd")
	if err != nil || !strings.Contains(command, "--update-agent '"+id+"' --update-from 'v0.1.0' --update-arch 'amd64'") ||
		!strings.Contains(command, "sha256sum --check") || strings.Contains(command, "--token") {
		t.Fatal("expected pinned command scoped to the existing identity and platform", err)
	}
	if _, ok := s.UpdateTarget("v0.1.0", "linux", "arm64"); ok {
		t.Fatal("matched a different architecture")
	}
	if _, ok := s.UpdateTarget("v0.1.0", "darwin", "amd64"); ok {
		t.Fatal("matched a different OS")
	}
	if _, err := s.UpdateCommand("https://panel.example", id, "v0.1.0", "linux", "amd64", ""); err == nil {
		t.Fatal("offered scripted update for an unknown installation method")
	}
	if err := os.WriteFile(dir+"/agent.tar.gz", []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateCommand("https://panel.example", id, "v0.1.0", "linux", "amd64", "linux-systemd"); err == nil {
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
