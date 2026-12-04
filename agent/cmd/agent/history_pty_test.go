//go:build !windows

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Unlike history listings through a pipe, these checks exercise the same PTY
// and cursor-up bytes used by the browser, with real startup files enabled.
func TestSessionHistoryPTY(t *testing.T) {
	for _, name := range []string{"bash", "zsh"} {
		t.Run(name, func(t *testing.T) {
			shell, err := exec.LookPath(name)
			if err != nil {
				t.Skip("target shell not installed")
			}
			home := t.TempDir()
			const original = "printf 'OC_%s\\n' OLD_ACCOUNT\n"
			history := filepath.Join(home, "shared_history")
			files := map[string]string{
				"shared_history": original,
				".profile":       ". \"$HOME/.bashrc\"\n",
				".bashrc": "export PATH=\"$HOME/bin:$PATH\"\n" +
					"alias oc_alias='printf OC_ALIAS_OK'\n" +
					"oc_function() { printf OC_FUNCTION_OK; }\n" +
					"HISTFILE=\"$HOME/shared_history\"\nhistory -r\nHISTSIZE=0\nset +o history\n" +
					"PROMPT_COMMAND='history -a; history -n'\nPS1='OC_READY> '\n",
				".zshrc": "export PATH=\"$HOME/bin:$PATH\"\n" +
					"alias oc_alias='printf OC_ALIAS_OK'\n" +
					"oc_function() { printf OC_FUNCTION_OK; }\n" +
					"HISTFILE=\"$HOME/shared_history\"\nfc -R \"$HISTFILE\"\nSAVEHIST=2000\n" +
					"setopt SHARE_HISTORY INC_APPEND_HISTORY\nPS1='OC_READY> '\n",
			}
			for file, content := range files {
				if err := os.WriteFile(filepath.Join(home, file), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for key, value := range map[string]string{"HOME": home, "ZDOTDIR": home, "TMPDIR": home, "ENV": ""} {
				t.Setenv(key, value)
			}
			m := newTerminalManager()
			start := func(id string) (*terminalSession, func(string) string) {
				s, err := m.open(id, shell, 100, 30, false)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(s.close)
				chunks := make(chan []byte, 32)
				go func() {
					defer close(chunks)
					buf := make([]byte, 4096)
					for {
						n, err := s.ptmx.Read(buf)
						if n > 0 {
							chunks <- bytes.Clone(buf[:n])
						}
						if err != nil {
							return
						}
					}
				}()
				roundTrip := func(input string) string {
					t.Helper()
					if input != "" {
						if err := s.writeInput([]byte(input)); err != nil {
							t.Fatal(err)
						}
					}
					var output strings.Builder
					timer := time.NewTimer(5 * time.Second)
					defer timer.Stop()
					for {
						select {
						case chunk, ok := <-chunks:
							if !ok {
								t.Fatalf("PTY closed before prompt: %s", output.String())
							}
							output.Write(chunk)
							if strings.Contains(output.String(), "OC_READY> ") {
								if strings.Contains(output.String(), "OC_OLD_ACCOUNT") {
									t.Fatalf("account history exposed: %s", output.String())
								}
								return output.String()
							}
						case <-timer.C:
							t.Fatalf("PTY prompt timeout: %s", output.String())
						}
					}
				}
				roundTrip("")
				return s, roundTrip
			}
			first, a := start("history-a")
			a("\x1b[A\r") // Initial recall must not execute a seeded account command.
			out := a("oc_alias; oc_function; printf ' PATH=%s\\n' \"$PATH\"\r")
			for _, marker := range []string{"OC_ALIAS_OK", "OC_FUNCTION_OK", home + "/bin:"} {
				if !strings.Contains(out, marker) {
					t.Fatalf("startup environment missing %s: %s", marker, out)
				}
			}
			a("printf 'OC_%s\\n' SESSION_A\r")
			if out := a("\x1b[A\r"); !strings.Contains(out, "OC_SESSION_A") {
				t.Fatalf("cursor-up did not execute current session command: %s", out)
			}
			second, b := start("history-b")
			if out := b("\x1b[A\r"); strings.Contains(out, "OC_SESSION_A") {
				t.Fatalf("concurrent session history leaked: %s", out)
			}
			b("printf 'OC_%s\\n' SESSION_B\r")
			if out := b("\x1b[A\r"); !strings.Contains(out, "OC_SESSION_B") {
				t.Fatalf("second session recall failed: %s", out)
			}
			if out := a("\x1b[A\r"); !strings.Contains(out, "OC_SESSION_A") || strings.Contains(out, "OC_SESSION_B") {
				t.Fatalf("concurrent session changed first session history: %s", out)
			}
			if err := first.writeInput([]byte("exit\r")); err != nil {
				t.Fatal(err)
			}
			waited := make(chan error, 1)
			go func() { waited <- first.cmd.Wait() }()
			select {
			case err := <-waited:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("shell did not exit")
			}
			second.close() // Abrupt disconnect must not persist its history either.
			if got, err := os.ReadFile(history); err != nil || string(got) != original {
				t.Fatal("persistent history changed", err)
			}
		})
	}
}

func TestDisabledReadonlyHistoryRejected(t *testing.T) {
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("readonly HISTSIZE=0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", isolatedShellCommand, "opscairn-shell", shell)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home}
	cmd.Stdin = strings.NewReader("echo UNSAFE_INTERACTIVE_COMMAND\nexit\n")
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "UNSAFE_INTERACTIVE_COMMAND") {
		t.Fatalf("must refuse disabled history that cannot be reset: %v %s", err, out)
	}
}
