package agentinstall

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestReleaseScripts(t *testing.T) {
	dir := t.TempDir()
	m := Manifest{FormatVersion: 1, Version: "v0.2.0-rc.2", Commit: strings.Repeat("a", 40)}
	for _, platform := range []string{"linux-amd64", "linux-arm64", "linux-armv7", "darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64"} {
		system, arch, _ := strings.Cut(platform, "-")
		name := platform + ".tar.gz"
		data := []byte(platform)
		if system == "windows" {
			name = platform + ".zip"
			var buf bytes.Buffer
			w := zip.NewWriter(&buf)
			for _, entry := range []string{"install-agent.ps1", "opscairn-agent.exe"} {
				f, err := w.Create(entry)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			data = buf.Bytes()
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		m.Targets = append(m.Targets, Target{OS: system, Arch: arch, Filename: name, Size: int64(len(data)), SHA256: digest, BinarySize: 1, BinarySHA256: digest})
	}
	writeManifest := func() {
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "agent-manifest.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest()
	scripts, err := ReleaseScripts(dir, m.Version, m.Commit)
	if err != nil || len(scripts) != 4 {
		t.Fatalf("release scripts: %v, count %d", err, len(scripts))
	}
	for name, system := range map[string]string{"install.sh": "linux", "install-macos.sh": "darwin", "install.ps1": "windows", "update.ps1": "windows"} {
		script := string(scripts[name])
		base := "https://github.com/naluoxi/opscairn/releases/download/" + m.Version + "/"
		if !strings.Contains(script, base) || strings.Contains(script, "/api/agent/artifacts/") {
			t.Errorf("%s: expected only release assets for Agent packages", name)
		}
		if strings.Contains(script, "@INSTALL_OUTPUT@") || strings.Contains(script, "@PACKAGE_DOWNLOAD@") ||
			strings.Contains(script, "@AGENT_") || strings.Contains(script, "@SHA_") {
			t.Fatalf("incomplete %s", name)
		}
		for _, target := range m.Targets {
			if strings.Contains(script, target.SHA256) != (target.OS == system) || strings.Contains(script, target.Filename) != (target.OS == system) {
				t.Errorf("%s: incorrect package mapping for %s", name, target.Filename)
			}
		}
		if strings.HasSuffix(name, ".sh") {
			check := exec.Command("bash", "-n")
			check.Stdin = strings.NewReader(script)
			if out, err := check.CombinedOutput(); err != nil {
				t.Fatal(err, string(out))
			}
		}
	}
	if _, err := ReleaseScripts(dir, "v0.2.0", m.Commit); err == nil {
		t.Fatal("accepted a different tag")
	}
	if _, err := ReleaseScripts(dir, m.Version, strings.Repeat("b", 40)); err == nil {
		t.Fatal("accepted a different commit")
	}
	if err := os.WriteFile(filepath.Join(dir, m.Targets[0].Filename), bytes.Repeat([]byte("x"), int(m.Targets[0].Size)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReleaseScripts(dir, m.Version, m.Commit); err == nil {
		t.Fatal("accepted corrupt archive")
	}
	m.Targets = m.Targets[1:]
	writeManifest()
	if _, err := ReleaseScripts(dir, m.Version, m.Commit); err == nil {
		t.Fatal("accepted incomplete release")
	}
}

func TestReleaseBootstrapCommands(t *testing.T) {
	s := Service{settings: config.Enrollment{AgentEndpoint: "panel.example:9091"}, manifest: Manifest{Version: "v0.2.0-rc.2"}}
	const base = "https://github.com/naluoxi/opscairn/releases/download/v0.2.0-rc.2/"
	const server = "http://panel.example/prefix"
	pin := strings.Repeat("d", 64)
	linux, err := s.ReplacementCommandWithOptions(server, "token'fixture", pin, installerOldID, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{base + "install.sh' | sudo sh -s -- --server '" + server + "'", "--endpoint 'panel.example:9091'", "--token " + shellQuote("token'fixture"), "--ca-sha256 '" + pin + "'", "--allow-http true", "--replace-agent '" + installerOldID + "'", "--disable-remote-update"} {
		if !strings.Contains(linux, part) {
			t.Errorf("missing %s", part)
		}
	}
	windows := s.WindowsRecoveryCommand(server, "token'fixture", pin, nil, installerOldID, true)
	for _, part := range []string{base + "install.ps1'", "-Server '" + server + "'", "-CaSha256 '" + pin + "'", "-EnrollmentToken 'token''fixture'", "-ReplaceAgentId '" + installerOldID + "'", "-DisableRemoteUpdate"} {
		if !strings.Contains(windows, part) {
			t.Errorf("missing %s", part)
		}
	}
	for _, command := range []string{linux, windows} {
		for _, unwanted := range []string{"mktemp", "installer=", "/api/agent/", "ScriptSha256", "PackageSha256", "latest/"} {
			if strings.Contains(command, unwanted) {
				t.Errorf("unexpected %q in release command", unwanted)
			}
		}
	}
}
