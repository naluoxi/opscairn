//go:build !windows

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestTerminalShell(t *testing.T) {
	for _, tc := range []struct{ requested, inherited, method, want string }{
		{"", "/usr/bin/false", "darwin-launchdaemon", "/bin/sh"},
		{"/bin/bash", "/usr/bin/false", "darwin-launchdaemon", "/bin/bash"},
		{"/usr/bin/false", "/bin/zsh", "darwin-launchdaemon", "/usr/bin/false"},
		{"", "/bin/zsh", "darwin-launchd", "/bin/zsh"},
		{"", "/usr/bin/false", "darwin-launchd", "/usr/bin/false"},
		{"", "/usr/bin/false", "linux-systemd", "/usr/bin/false"},
		{"", "/usr/bin/fish", "darwin-launchdaemon", "/usr/bin/fish"},
		{"", "", "", "/bin/sh"},
	} {
		if got := terminalShell(tc.requested, tc.inherited, tc.method); got != tc.want {
			t.Errorf("terminalShell(%q, %q, %q) = %q, want %q", tc.requested, tc.inherited, tc.method, got, tc.want)
		}
	}
}

func TestTerminalStartsInHome(t *testing.T) {
	home := t.TempDir()
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("ENV", "")
	m := newTerminalManager()
	s, err := m.open("home", "/bin/sh", 80, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	if err := s.writeInput([]byte("printf 'OC_CWD_%s:%s\\n' CHECK \"$PWD\"\nexit\n")); err != nil {
		t.Fatal(err)
	}
	done := make(chan []byte, 1)
	go func() {
		output, _ := io.ReadAll(s.ptmx)
		done <- output
	}()
	select {
	case output := <-done:
		if !strings.Contains(string(output), "OC_CWD_CHECK:"+home) {
			t.Fatalf("terminal did not start in HOME: %s", output)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("terminal did not exit")
	}
}

func TestTerminalRejectsUnavailableHome(t *testing.T) {
	t.Setenv("HOME", filepath.Join(t.TempDir(), "missing"))
	if s, err := newTerminalManager().open("home", "/bin/sh", 80, 24, false); err == nil {
		s.close()
		t.Fatal("terminal must not fall back to the Agent working directory")
	}
}

func TestIsolatedShellHistory(t *testing.T) {
	for _, name := range []string{"bash", "zsh", "sh", "ash", "dash"} {
		t.Run(name, func(t *testing.T) {
			shell, err := exec.LookPath(name)
			if err != nil {
				t.Skip("shell not installed")
			}
			home := t.TempDir()
			history := filepath.Join(home, "shared_history")
			const original = "echo ACCOUNT_HISTORY_SENTINEL\n"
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
			for session, current := range []string{"echo SESSION_COMMAND\n", ""} {
				cmd := exec.CommandContext(ctx, "/bin/sh", "-c", isolatedShellCommand, "opscairn-shell", shell)
				cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "HISTFILE=" + history, "TMPDIR=" + home, "ZDOTDIR=" + filepath.Join(home, "zconfig")}
				input := "printf 'ENV=%s/%s HIST=%s PROMPT=%s\\n' \"$OPS_PROFILE\" \"$OPS_RC\" \"$HISTFILE\" \"$PS1\"\nops_alias\nops_function\nops_env_probe\n" + current + shellHistoryListing + "\nexit\n"
				output, err := shellHistoryOutput(cmd, input)
				if err != nil {
					t.Fatalf("shell failed: %v\n%s", err, output)
				}
				text := string(output)
				if strings.Contains(text, "ACCOUNT_HISTORY_SENTINEL") {
					t.Fatalf("loaded account history or startup config: %s", text)
				}
				for _, marker := range []string{"ENV=loaded/loaded HIST=/dev/null PROMPT=OC_PROMPT> ", "ALIAS_LOADED", "FUNCTION_LOADED", "PATH_LOADED"} {
					if !strings.Contains(text, marker) {
						t.Fatalf("normal environment missing %s: %s", marker, text)
					}
				}
				assertShellHistoryListing(t, name, text, "echo SESSION_COMMAND", session == 0)
				leftovers, err := filepath.Glob(filepath.Join(home, "opscairn-shell.*"))
				if err != nil || len(leftovers) != 0 {
					t.Fatal("bootstrap files were not cleaned up", leftovers, err)
				}
				got, err := os.ReadFile(history)
				if err != nil || string(got) != original {
					t.Fatal("account history modified", err)
				}
			}
		})
	}
}

func TestUnsupportedShellRejected(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", isolatedShellCommand, "opscairn-shell", "/usr/bin/fish")
	if err := cmd.Run(); err == nil {
		t.Fatal("unsupported shell must not fall back to shared history")
	}
}

// BusyBox ash records interactive history only on a terminal. Capture command
// output separately so terminal input echo cannot satisfy the history checks.
func shellHistoryOutput(cmd *exec.Cmd, input string) ([]byte, error) {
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
