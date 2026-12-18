package agentinstall

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Run the shared Bash UI under a real pseudo-terminal, without touching services.
func TestInstallerTerminalOutput(t *testing.T) {
	script, err := exec.LookPath("script")
	if err != nil {
		t.Skip("requires util-linux script")
	}
	if version, _ := exec.Command(script, "--version").Output(); !strings.Contains(string(version), "util-linux") {
		t.Skip("requires util-linux script")
	}
	const demo = `set -eu
source assets/installer-output.sh
trap 'finish_step failed' EXIT
banner v1 'Linux / amd64' systemd
step 1 '下载并校验安装包' 'Download and verify package'
sleep 0.25
if [ "$FAIL" = yes ]; then
    quiet bash -c 'echo offline >&2; exit 2' || fail '下载失败' 'Download failed' 2
fi
install_result 'Agent 服务已启动' 'Agent service started'
`
	for _, tc := range []struct {
		name, lang, width, fail string
		want, omit              []string
	}{
		{"Chinese", "zh_CN.UTF-8", "80", "no", []string{"╔═╗", "Agent v1 · Linux amd64 · systemd", "✓  下载并校验安装包", "Agent 服务已启动"}, []string{"✗", "[1/3]"}},
		{"failure", "C.UTF-8", "80", "yes", []string{"✗  Download and verify package", "offline", "[Error] Download failed"}, []string{"✓", "Agent service started"}},
		{"ASCII", "C", "80", "no", []string{"OpsCairn Agent", "+  Download and verify package"}, []string{"╔", "✓", "⠋", "·"}},
		{"narrow", "C.UTF-8", "40", "no", []string{"[1/3] Download and verify package", "[OK] Agent service started"}, []string{"╔", "✓", "⠋"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, script, "-qec", `bash -c "$DEMO"`, "/dev/null")
			cmd.Env = []string{
				"PATH=/usr/bin:/bin", "TERM=xterm", "NO_COLOR=1", "DEMO=" + demo,
				"LANG=" + tc.lang, "COLUMNS=" + tc.width, "FAIL=" + tc.fail,
			}
			out, err := cmd.CombinedOutput()
			if (err != nil) != (tc.fail == "yes") || (err != nil && cmd.ProcessState.ExitCode() != 2) {
				t.Fatalf("unexpected status %v: %s", err, out)
			}
			for _, fragment := range tc.want {
				if !strings.Contains(string(out), fragment) {
					t.Errorf("missing %q in %q", fragment, out)
				}
			}
			for _, fragment := range append(tc.omit, "\x1b") {
				if strings.Contains(string(out), fragment) {
					t.Errorf("unexpected %q in %q", fragment, out)
				}
			}
		})
	}
}
