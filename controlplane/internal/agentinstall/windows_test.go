package agentinstall

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestWindowsTargetRequiresInstallerAndAgent(t *testing.T) {
	for _, hasInstaller := range []bool{false, true} {
		dir := t.TempDir()
		target := Target{OS: "windows", Arch: "amd64", Filename: "windows.zip"}
		file, err := os.Create(filepath.Join(dir, target.Filename))
		if err != nil {
			t.Fatal(err)
		}
		archive := zip.NewWriter(file)
		for _, name := range []string{"opscairn-agent.exe", "install-agent.ps1"} {
			if name == "install-agent.ps1" && !hasInstaller {
				continue
			}
			if _, err := archive.Create(name); err != nil {
				t.Fatal(err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		info, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		_ = file.Close()
		target.Size = info.Size()
		s := Service{settings: config.Enrollment{ArtifactsDir: dir}, manifest: Manifest{Targets: []Target{target}}}
		if ok := len(s.WindowsTargets()) != 0; ok != hasInstaller {
			t.Fatalf("installer present=%t, target available=%t", hasInstaller, ok)
		}
	}
}

func TestWindowsCommandPinsPackageAndCA(t *testing.T) {
	packageDigest, caDigest, arm64Digest := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	s := Service{settings: config.Enrollment{AgentEndpoint: "agent.example:9091"}}
	targets := []Target{
		{Arch: "amd64", Filename: "windows.zip", SHA256: packageDigest},
		{Arch: "arm64", Filename: "windows-arm64.zip", SHA256: arm64Digest},
	}
	command := s.WindowsCommand("http://panel.example/prefix", "token'fixture", caDigest, targets)
	script := string(WindowsScript(targets))
	scriptDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
	for _, want := range []string{
		"-Uri 'http://panel.example/prefix/api/agent/install-windows.ps1'",
		"-ScriptSha256 '" + scriptDigest + "'",
		"-PackageSha256 '" + packageDigest + "'",
		"-Arm64PackageSha256 '" + arm64Digest + "'",
		"-CaSha256 '" + caDigest + "'",
		"-EnrollmentToken 'token''fixture'",
		"-Endpoint 'agent.example:9091'",
	} {
		if !strings.Contains(command, want) {
			t.Errorf("missing %q from Windows command", want)
		}
	}
	if strings.Index(command, "$actual -ine $ScriptSha256") >= strings.Index(command, "[scriptblock]::Create") {
		t.Fatal("HTTP must check script bytes before passing them to PowerShell")
	}
	if strings.Count(script, "Get-FileHash") != 2 ||
		strings.Count(script, "-MaximumRedirection 0") != 2 ||
		!strings.Contains(script, "9 { $asset = 'windows.zip'; $expectedPackageSha256 = $PackageSha256 }") ||
		!strings.Contains(script, "12 { $asset = 'windows-arm64.zip'; $expectedPackageSha256 = $Arm64PackageSha256 }") ||
		!strings.Contains(script, "-ine $expectedPackageSha256") ||
		!strings.Contains(script, "/api/agent/ca.pem") ||
		strings.Index(script, "-ine $CaSha256") >= strings.Index(script, "Expand-Archive") {
		t.Fatal("package and CA must be verified before extraction or execution")
	}
	const oldID = "f7627100-850f-47ec-9471-dee621c8b9a1"
	recovery := s.WindowsRecoveryCommand("http://panel.example/prefix", "fixture-token", caDigest, targets, oldID, true)
	if strings.Contains(command, "-DisableRemoteUpdate") || !strings.Contains(recovery, " -DisableRemoteUpdate") {
		t.Fatal("only the opted-out installation should disable remote updates")
	}
	if strings.Contains(command, "-ReplaceAgentId") ||
		!strings.Contains(recovery, "-ReplaceAgentId '"+oldID+"'") ||
		!strings.Contains(recovery, scriptDigest) || !strings.Contains(recovery, "-CaSha256 '"+caDigest+"'") {
		t.Fatal("recovery must explicitly bind the old ID and retain the script and CA pins")
	}
	https := s.WindowsCommand("https://panel.example/prefix", "a-secret", "", targets)
	if !strings.HasPrefix(https, "& ([scriptblock]::Create((irm ") ||
		!strings.Contains(https, "'https://panel.example/prefix/api/agent/install-windows.ps1'") ||
		!strings.Contains(https, "-EnrollmentToken 'a-secret' -PackageSha256 '"+packageDigest+"'") ||
		strings.Contains(https, "ScriptSha256") || strings.Contains(https, "CaSha256") || strings.Contains(https, "\n") {
		t.Fatal("trusted HTTPS must use a short, parameterized command without a URL secret")
	}
	mixed := s.WindowsCommand("https://panel.example/prefix", "a-secret", caDigest, targets)
	if !strings.Contains(mixed, "-Uri 'https://panel.example/prefix/api/agent/install-windows.ps1'") ||
		!strings.Contains(mixed, "-ScriptSha256 '"+scriptDigest+"'") ||
		!strings.Contains(mixed, "-CaSha256 '"+caDigest+"'") {
		t.Fatal("HTTPS downloads from an HTTP Panel origin must retain their pins")
	}
}

func TestWindowsPinnedCommandCopiesAsOneLine(t *testing.T) {
	service := Service{settings: config.Enrollment{AgentEndpoint: "agent.example:9091"}}
	targets := []Target{{Arch: "amd64", Filename: "windows.zip", SHA256: strings.Repeat("a", 64)}}
	for _, server := range []string{"http://panel.example", "https://panel.example"} {
		t.Run(server, func(t *testing.T) {
			command := service.WindowsCommand(server, "fixture-token", strings.Repeat("b", 64), targets)
			if strings.ContainsAny(command, "\r\n\x60") {
				t.Errorf("pinned Windows command contains a newline or PowerShell continuation: %q", command)
			}
		})
	}
}

func TestWindowsUpdatePinsInstallerAndExactRelease(t *testing.T) {
	dir := t.TempDir()
	content := []byte("windows package fixture")
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	target := Target{OS: "windows", Arch: "amd64", Filename: "new-windows.zip", SHA256: digest, Size: int64(len(content))}
	path := filepath.Join(dir, target.Filename)
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	service := Service{
		settings: config.Enrollment{ArtifactsDir: dir},
		manifest: Manifest{Version: "v0.83.2-rc.1", Targets: []Target{target}},
	}
	const id = "12345678-1234-1234-1234-123456789abc"
	for _, base := range []string{"http://panel.example/prefix", "https://panel.example/prefix"} {
		command, err := service.UpdateCommand(base, id, "v0.83.1", "windows", "amd64", "", false)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"-Uri '" + base + "/api/agent/update-windows.ps1'",
			"-ScriptSha256 '" + fmt.Sprintf("%x", sha256.Sum256([]byte(WindowsUpdateScript()))) + "'",
			"-PackageUri '" + base + "/api/agent/artifacts/new-windows.zip'",
			"-PackageSha256 '" + digest + "'",
			"-ExpectedAgentId '" + id + "'",
			"-FromVersion 'v0.83.1' -ToVersion 'v0.83.2-rc.1' -Architecture 'amd64'",
		} {
			if !strings.Contains(command, want) {
				t.Errorf("missing %q from Windows update command", want)
			}
		}
		if strings.Contains(command, "-EnrollmentToken") || strings.Contains(command, "-Force") || strings.Contains(command, "-CaSha256") || strings.ContainsAny(command, "\r\n") {
			t.Fatal("Windows update command must use the existing identity and remain a single line")
		}
	}
	if _, err := service.UpdateCommand("https://panel.example", id, "v0.83.2-rc.1", "windows", "amd64", "", false); err == nil {
		t.Fatal("same-version update was offered")
	}
	command, err := service.UpdateCommand("https://panel.example", id, "v0.83.2", "windows", "amd64", "", true)
	if err != nil || !strings.Contains(command, "-Force") || !strings.Contains(command, "-ExpectedAgentId '"+id+"'") {
		t.Fatal("forced Windows downgrade omitted its switch or identity", err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", len(content))), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateCommand("https://panel.example", id, "v0.83.1", "windows", "amd64", "", true); err == nil {
		t.Fatal("corrupt package was accepted")
	}
}

// The ZIP installer runs standalone, while a migration runs the script
// embedded in Panel. Both must grant the same narrowly scoped permissions.
func TestWindowsServiceUpdatePermissions(t *testing.T) {
	install, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "windows", "install-agent.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	permissions := func(script string) string {
		t.Helper()
		_, body, found := strings.Cut(strings.ReplaceAll(script, "\r\n", "\n"), "function Enable-UpdateService {")
		if !found {
			t.Fatal("missing service SID configuration")
		}
		body, _, found = strings.Cut(body, "\n}")
		if !found {
			t.Fatal("incomplete service SID configuration")
		}
		return body
	}
	policy := permissions(string(install))
	if policy != permissions(WindowsUpdateScript()) {
		t.Fatal("fresh installations and migrated services grant different permissions")
	}
	for _, want := range []string{`sidtype $ServiceName unrestricted`, `NT SERVICE\$ServiceName`, `'AccessAllowed', 0x15, $sid`, `Set-Acl -LiteralPath $bin`} {
		if !strings.Contains(policy, want) {
			t.Errorf("missing %q in service SID configuration", want)
		}
	}
	if strings.Contains(string(install), "& $agent ") || !strings.Contains(string(install), "& $stage '-endpoint'") {
		t.Fatal("elevated enrollment must use the protected staging location")
	}
	script := strings.ReplaceAll(WindowsUpdateScript(), "\r\n", "\n")
	if !strings.Contains(script, "if ($agent -eq $legacy) {\n        Assert-AgentVersion $agent $FromVersion") || !strings.Contains(script, `-ine "$FromVersion $oldHash"`) {
		t.Fatal("never execute the service-writable image for an administrative version check")
	}
}
