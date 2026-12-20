package sshaccess

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// 执行实际的 SSH 启动脚本；网络握手另由 transport_test 覆盖。
func TestSSHHistoryLauncher(t *testing.T) {
	bootstrap, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX target shell not available on this test host")
	}
	for _, name := range []string{"bash", "zsh", "sh", "ash", "dash", "unsupported"} {
		t.Run(name, func(t *testing.T) {
			shell := "/unsupported"
			if name != "unsupported" {
				var err error
				shell, err = exec.LookPath(name)
				if err != nil {
					t.Skip("target shell not installed")
				}
			}
			home := t.TempDir()
			const original = "echo OTHER_SESSION_SENTINEL\n"
			history := filepath.Join(home, "shared_history")
			if err := os.WriteFile(history, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			rcFiles := map[string]string{
				".profile":  "export OPS_PROFILE=loaded\n[ -z \"${BASH_VERSION-}\" ] || . \"$HOME/.bashrc\"\n",
				".bashrc":   "export OPS_RC=loaded\nPATH=\"$HOME/opt/bin:$PATH\"\nHISTFILE=\"$HOME/shared_history\"\nPROMPT_COMMAND='history -a; history -n'\nalias ops_alias='echo ALIAS_LOADED'\nops_function() { echo FUNCTION_LOADED; }\nPS1='OC_PROMPT> '\n",
				".zshenv":   "export OPS_ZSHENV=loaded\n",
				".zprofile": "export OPS_PROFILE=loaded\n",
				".zshrc":    "export OPS_RC=loaded\nPATH=\"$HOME/opt/bin:$PATH\"\nHISTFILE=\"$HOME/shared_history\"\nSAVEHIST=2000\nsetopt SHARE_HISTORY INC_APPEND_HISTORY\nalias ops_alias='echo ALIAS_LOADED'\nops_function() { echo FUNCTION_LOADED; }\nPS1='OC_PROMPT> '\n",
				".zlogin":   "HISTFILE=\"$HOME/shared_history\"\nexport OPS_ZLOGIN=loaded\n",
			}
			if name == "sh" || name == "ash" || name == "dash" {
				rcFiles[".profile"] += "export OPS_RC=loaded\nPATH=\"$HOME/opt/bin:$PATH\"\nHISTFILE=\"$HOME/shared_history\"\nalias ops_alias='echo ALIAS_LOADED'\nops_function() { echo FUNCTION_LOADED; }\nPS1='OC_PROMPT> '\n"
			}
			for rc, content := range rcFiles {
				dir := home
				if strings.HasPrefix(rc, ".z") {
					dir = filepath.Join(home, "zconfig")
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(dir, rc), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			bin := filepath.Join(home, "opt", "bin")
			if err := os.MkdirAll(bin, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "ops_env_probe"), []byte("#!/bin/sh\necho PATH_LOADED\n"), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for session, current := range []string{"echo SSH_SESSION_COMMAND\n", ""} {
				cmd := exec.CommandContext(ctx, bootstrap, "-c", isolatedShellCommand)
				cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + filepath.Join(home, "zconfig"), "PATH=" + os.Getenv("PATH"), "SHELL=" + shell, "HISTFILE=" + history, "TMPDIR=" + home}
				input := "printf 'ENV=%s/%s HIST=%s PROMPT=%s\\n' \"$OPS_PROFILE\" \"$OPS_RC\" \"$HISTFILE\" \"$PS1\"\nops_alias\nops_function\nops_env_probe\n" + current + shellHistoryListing + "\nexit\n"
				out, err := shellHistoryOutput(cmd, input)
				if name == "unsupported" {
					if err == nil || !strings.Contains(string(out), "unsupported shell") {
						t.Fatalf("must reject unsupported shell: %v %s", err, out)
					}
					return
				}
				if err != nil {
					t.Fatalf("launcher failed: %v %s", err, out)
				}
				if strings.Contains(string(out), "OTHER_SESSION_SENTINEL") {
					t.Fatalf("loaded shared history or startup files: %s", out)
				}
				for _, marker := range []string{"ENV=loaded/loaded HIST=/dev/null PROMPT=OC_PROMPT> ", "ALIAS_LOADED", "FUNCTION_LOADED", "PATH_LOADED"} {
					if !strings.Contains(string(out), marker) {
						t.Fatalf("normal environment missing %s: %s", marker, out)
					}
				}
				assertShellHistoryListing(t, name, string(out), "echo SSH_SESSION_COMMAND", session == 0)
				leftovers, err := filepath.Glob(filepath.Join(home, "opscairn-shell.*"))
				if err != nil || len(leftovers) != 0 {
					t.Fatal("bootstrap files were not cleaned up", leftovers, err)
				}
				got, err := os.ReadFile(history)
				if err != nil || string(got) != original {
					t.Fatal("shared history changed", err)
				}
			}
		})
	}
}

func TestShellBootstrapParity(t *testing.T) {
	agentScript, err := os.ReadFile("../../../agent/cmd/agent/shell-init.sh")
	if err != nil {
		t.Fatal(err)
	}
	if string(agentScript) != isolatedShellCommand {
		t.Fatal("Agent and SSH history/environment policies diverged")
	}
}

func TestShellHistorySettingsCannotBeReset(t *testing.T) {
	for _, name := range []string{"bash", "zsh"} {
		t.Run(name, func(t *testing.T) {
			shell, err := exec.LookPath(name)
			if err != nil {
				t.Skip("target shell not installed")
			}
			home := t.TempDir()
			rc := ".bashrc"
			if name == "zsh" {
				rc = ".zshrc"
			}
			if err := os.WriteFile(filepath.Join(home, rc), []byte("readonly HISTFILE=\"$HOME/shared_history\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", isolatedShellCommand)
			cmd.Env = []string{"HOME=" + home, "SHELL=" + shell, "PATH=" + os.Getenv("PATH"), "ZDOTDIR=" + home, "TMPDIR=" + home}
			cmd.Stdin = strings.NewReader("echo UNSAFE_INTERACTIVE_COMMAND\nexit\n")
			out, err := cmd.CombinedOutput()
			if err == nil || strings.Contains(string(out), "UNSAFE_INTERACTIVE_COMMAND") {
				t.Fatalf("must refuse a shell whose history settings cannot be reset: %v %s", err, out)
			}
		})
	}
}

func TestProfileExecsInteractiveZsh(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	home := t.TempDir()
	history := filepath.Join(home, "shared_history")
	const original = "echo PREVIOUS_SESSION_SENTINEL\n"
	files := map[string]string{
		"shared_history": original,
		".profile":       "export OPS_PROFILE=loaded\nexec '" + strings.ReplaceAll(zsh, "'", "'\\''") + "' -i\n",
		".zshrc":         "export OPS_RC=loaded\nHISTFILE=\"$HOME/shared_history\"\nSAVEHIST=1000\nsetopt SHARE_HISTORY\nalias ops_alias='echo TRANSITION_ALIAS'\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", isolatedShellCommand)
	cmd.Env = []string{"HOME=" + home, "SHELL=/bin/sh", "PATH=" + os.Getenv("PATH"), "ZDOTDIR=" + home, "TMPDIR=" + home}
	cmd.Stdin = strings.NewReader("printf 'ENV=%s/%s HIST=%s\\n' \"$OPS_PROFILE\" \"$OPS_RC\" \"$HISTFILE\"\nops_alias\necho CURRENT_SESSION_COMMAND\nfc -l 1\nexit\n")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ENV=loaded/loaded HIST=/dev/null") || !strings.Contains(string(out), "TRANSITION_ALIAS") || strings.Contains(string(out), "PREVIOUS_SESSION_SENTINEL") {
		t.Fatalf("profile exec transition lost environment/history isolation: %v %s", err, out)
	}
	got, err := os.ReadFile(history)
	if err != nil || string(got) != original {
		t.Fatal("shared history changed after shell transition", err)
	}
}

// BusyBox ash records interactive history only on a terminal. Capture command
// output separately so terminal input echo cannot satisfy the history checks.
func shellHistoryOutput(cmd *exec.Cmd, input string) ([]byte, error) {
	if runtime.GOOS == "windows" {
		cmd.Stdin = strings.NewReader(input)
		return cmd.CombinedOutput()
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 160, Rows: 30})
	if err != nil {
		return nil, err
	}
	defer terminal.Close()
	go io.Copy(io.Discard, terminal)
	_, writeErr := io.WriteString(terminal, input)
	if err := cmd.Wait(); err != nil {
		return output.Bytes(), err
	}
	return output.Bytes(), writeErr
}

// Probe the launched shell, since sh/ash/dash names do not identify build-time
// history capabilities. A present history command must succeed; errors fail.
const shellHistoryListing = `
printf 'OC_HISTORY_BEGIN_%s\n' CHECK
if [ -n "${ZSH_VERSION-}" ]; then
  printf 'OC_HISTORY_CAPABILITY=%s\n' fc
  fc -l 1 || exit 125
elif [ "$(command -v history)" = history ]; then
  printf 'OC_HISTORY_CAPABILITY=%s\n' history
  history || exit 125
elif [ "$(command -v fc)" = fc ]; then
  printf 'OC_HISTORY_CAPABILITY=%s\n' fc
  fc -l 1 || exit 125
else
  printf 'OC_HISTORY_CAPABILITY=%s\n' none
fi
printf 'OC_HISTORY_END_%s\n' CHECK
`

func assertShellHistoryListing(t *testing.T, shell, output, command string, currentSession bool) {
	t.Helper()
	if !currentSession && strings.Contains(output, command) {
		t.Fatalf("previous session command exposed in a new session: %s", output)
	}
	// Delimit actual listing output; interactive input echo cannot prove recall.
	begin := strings.Index(output, "OC_HISTORY_BEGIN_CHECK")
	end := strings.Index(output, "OC_HISTORY_END_CHECK")
	if begin < 0 || end <= begin {
		t.Fatalf("missing history capability/listing result: %s", output)
	}
	listing := output[begin:end]
	hasHistory := strings.Contains(listing, "OC_HISTORY_CAPABILITY=history") || strings.Contains(listing, "OC_HISTORY_CAPABILITY=fc")
	if !hasHistory {
		if !strings.Contains(listing, "OC_HISTORY_CAPABILITY=none") || shell == "bash" || shell == "zsh" {
			t.Fatalf("expected native history capability missing: %s", listing)
		}
		t.Log("no native history; environment, isolation and persistence checks still run")
		return
	}
	if strings.Contains(listing, command) != currentSession {
		t.Fatalf("history must contain only this session's commands (current=%v): %s", currentSession, listing)
	}
}
