package agentinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsEnrollmentExitCode(t *testing.T) {
	installer, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "windows", "install-agent.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	// Exercise only enrollment, without registering a service or requiring elevation.
	const start = "function Invoke-AgentEnrollment"
	_, rest, found := strings.Cut(string(installer), start)
	body, _, end := strings.Cut(rest, "\n}")
	if !found || !end {
		t.Fatal("missing enrollment function")
	}
	script := start + body + `
}
$ErrorActionPreference = 'Stop'
$global:LASTEXITCODE = 0
$stage = $env:TEST_AGENT
try {
    Invoke-AgentEnrollment 'ca.pem' 'enrollment failed'
} catch {
    exit 42
}
exit 0
`
	for _, tc := range []struct {
		name    string
		program string
		want    int
	}{
		{"success with stderr", "@echo enrolled 1>&2\r\n@exit /b 0", 0},
		{"nonzero exit", "@exit /b 7", 42},
		{"launch failure after success", "", 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := filepath.Join(t.TempDir(), "agent.cmd")
			if tc.program != "" {
				if err := os.WriteFile(stage, []byte(tc.program), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
			cmd.Env = append(os.Environ(), "TEST_AGENT="+stage)
			output, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.want {
				t.Fatalf("expected exit %d, got %v (%v): %s", tc.want, cmd.ProcessState, err, output)
			}
		})
	}
}
