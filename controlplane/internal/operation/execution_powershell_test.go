package operation

import (
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
)

func TestPowerShellWorkingDirectory(t *testing.T) {
	for _, cwd := range []string{`C:\`, `d:/tools`, `\\server\share`, `\\server\share\dir`} {
		if !shellDirectoryAbsolute(execution.PowerShell, cwd) {
			t.Errorf("rejected Windows absolute directory %q", cwd)
		}
	}
	for _, cwd := range []string{`C:tools`, `/tmp`, `\Windows`, `\\server`, `relative`} {
		if shellDirectoryAbsolute(execution.PowerShell, cwd) {
			t.Errorf("accepted Windows relative directory %q", cwd)
		}
	}
	if !shellDirectoryAbsolute("", "/tmp") || shellDirectoryAbsolute("", `C:\Windows`) {
		t.Error("legacy POSIX directories changed")
	}
}

func TestPowerShellRoutesUnclassifiedCommandsByMode(t *testing.T) {
	binding := executionBinding{ExecutionSessionView: ExecutionSessionView{Shell: execution.PowerShell, CWD: `C:\Windows`}}
	request := ExecutionRequest{Command: `$global:qa='value'; Get-Location`}
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		risk := executionRisk(mode, "execute_shell", request, binding)
		if risk.Denied || risk.Mandatory || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
			t.Errorf("mode %s: unexpected routing %+v", mode, risk)
		}
	}
}
