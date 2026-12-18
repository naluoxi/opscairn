package agentinstall

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestArtifactIntegrityAndCommandQuoting(t *testing.T) {
	directory := t.TempDir()
	content := []byte("verified binary archive")
	digest := sha256.Sum256(content)
	target := Target{OS: "linux", Arch: "amd64", Filename: "opscairn-agent-test-linux-amd64.tar.gz", Size: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
	s := &Service{settings: config.Enrollment{PublicURL: "https://panel.example", AgentEndpoint: "agent.example:9091", ArtifactsDir: directory}, manifest: Manifest{Version: "v1", Targets: []Target{target}}}
	filename := filepath.Join(directory, target.Filename)
	if err := os.WriteFile(filename, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if !s.Ready() {
		t.Fatal("valid artifact unavailable")
	}
	file, _, err := s.OpenArtifact(target.Filename)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	if _, _, err := s.OpenArtifact("../" + target.Filename); !os.IsNotExist(err) {
		t.Fatal("accepted traversal")
	}
	content[0] ^= 1
	if err := os.WriteFile(filename, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if !s.Ready() {
		t.Fatal("script availability depends on disk contents")
	}
	if _, _, err := s.OpenArtifact(target.Filename); err == nil {
		t.Fatal("served tampered archive")
	}
	command := s.Command(s.settings.PublicURL, "token'\"; touch /tmp/forbidden; $(id)", "CA'\"$()")
	if !strings.HasPrefix(command, "curl --disable -fsSL ") || !strings.Contains(command, " | sudo sh -s -- --server ") || strings.Contains(command, "mktemp") {
		t.Fatal("installation preparation leaked into generated command")
	}
	check := exec.Command("bash", "-n")
	check.Stdin = strings.NewReader(command)
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("unsafe command syntax: %s", out)
	}
	if strings.Contains(command, "?token=") || strings.Contains(command, "curl -k") {
		t.Fatal("unsafe bootstrap")
	}
	script, err := s.Script()
	if err != nil {
		t.Fatal(err)
	}
	check = exec.Command("bash", "-n")
	check.Stdin = strings.NewReader(string(script))
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("invalid rendered installer: %s", out)
	}
	if strings.Contains(string(script), "# @AGENT_") {
		t.Fatal("unresolved template")
	}
}

func TestInstallationCommandCarriesOnlyOptionalCAPin(t *testing.T) {
	service := &Service{settings: config.Enrollment{AgentEndpoint: "agent.example:9091"}}
	const server = "https://panel.example"
	pin := strings.Repeat("1", 64)
	for _, digest := range []string{"", pin} {
		command := service.Command(server, "test-token", digest)
		if strings.Contains(command, "--ca-base64") || strings.Contains(command, "--ca-sha256") != (digest != "") ||
			digest != "" && !strings.Contains(command, "--ca-sha256 '"+pin+"'") {
			t.Fatal("command did not preserve the intended CA pin contract")
		}
	}
}

func TestStreamedInstallerRequiresCompleteFunction(t *testing.T) {
	service := &Service{manifest: Manifest{Version: "v1", Targets: []Target{}}}
	script, err := service.Script()
	if err != nil {
		t.Fatal(err)
	}
	end := strings.LastIndex(string(script), "\nbootstrap_agent \"$@\"\n")
	if end < 0 {
		t.Fatal("installer must invoke only at the end")
	}
	definition := string(script[:end])
	check := exec.Command("sh", "-s")
	check.Stdin = strings.NewReader(definition + "\nprintf 'definition-only'\n")
	if output, err := check.CombinedOutput(); err != nil || string(output) != "definition-only" {
		t.Fatal("function definition performed installation work", err)
	}
	// Each truncated prefix must only define functions or fail parsing. It must
	// never reach the root/systemd checks or execute a partial installer.
	lines := strings.Split(definition, "\n")
	for cut := 1; cut < len(lines); cut += 7 {
		check := exec.Command("sh", "-s")
		check.Stdin = strings.NewReader(strings.Join(lines[:cut], "\n"))
		output, _ := check.CombinedOutput()
		for _, text := range []string{"请以 root", "当前系统未运行", "Agent 服务已启动", "Run the installation command as root", "[1/3]"} {
			if strings.Contains(string(output), text) {
				t.Fatalf("truncated prefix executed at line %d", cut)
			}
		}
	}
}

func TestHTTPCommandChecksScriptBeforeExecuting(t *testing.T) {
	const publicURL = "http://192.168.1.10:8080"
	service := &Service{settings: config.Enrollment{AgentEndpoint: "agent.example:9091"}, manifest: Manifest{Version: "v1"}}
	script, err := service.Script()
	if err != nil {
		t.Fatal(err)
	}
	command, err := service.ReplacementCommand(publicURL, "test-token", "test-ca", installerOldID)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"curl": "#!/bin/sh\nwhile [ \"$1\" != --output ]; do shift; done\ncat \"$TEST_DOWNLOAD\" > \"$2\"\n",
		"sudo": "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$TEST_SUDO_ARGS\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	download := filepath.Join(dir, "download")
	called := filepath.Join(dir, "sudo-args")
	for _, tampered := range []bool{true, false} {
		content := script
		if tampered {
			content = []byte("untrusted download")
		}
		if err := os.WriteFile(download, content, 0o600); err != nil {
			t.Fatal(err)
		}
		check := exec.Command("bash", "-c", command)
		check.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "TEST_DOWNLOAD="+download, "TEST_SUDO_ARGS="+called)
		if output, err := check.CombinedOutput(); (err != nil) != tampered {
			t.Fatalf("tampered=%v: %v %s", tampered, err, output)
		}
		args, err := os.ReadFile(called)
		if tampered {
			if !os.IsNotExist(err) {
				t.Fatal("tampered script reached sudo")
			}
		} else if err != nil || !strings.Contains(string(args), "--allow-http\ntrue\n--server\n"+publicURL+"\n--endpoint\nagent.example:9091\n") ||
			!strings.Contains(string(args), "--replace-agent\n"+installerOldID+"\n") {
			t.Fatal("verified script did not receive the expected distinct addresses and replacement identity")
		}
	}
}
