//go:build !windows

package main

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"github.com/creack/pty"
)

type terminalPTY struct {
	ptmx        *os.File
	cmd         *exec.Cmd
	wait        sync.Once
	namespaceMu sync.Mutex
	namespace   *os.File
	exitCode    int32
}

func terminalShell(requested, inherited, method string) string {
	if requested != "" {
		return requested
	}
	// launchd inherits the dedicated service account's non-login shell.
	if inherited == "" || (method == "darwin-launchdaemon" && inherited == "/usr/bin/false") {
		return "/bin/sh"
	}
	return inherited
}

func startTerminalPTY(shell string, cols, rows int, privateMountNamespace bool) (*terminalPTY, error) {
	shell = terminalShell(shell, os.Getenv("SHELL"), installMethod)
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("获取终端 HOME 失败: %w", err)
	}
	makeCommand := func() *exec.Cmd {
		cmd := exec.Command("/bin/sh", "-c", isolatedShellCommand, "opscairn-shell", shell)
		cmd.Dir = home
		cmd.Env = append(os.Environ(), "TERM=xterm-256color")
		return cmd
	}
	cmd := makeCommand()
	size := &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}
	if privateMountNamespace && configureTerminalNamespace(cmd) {
		ptmx, err := pty.StartWithSize(cmd, size)
		if err == nil {
			namespace, err := os.Open(fmt.Sprintf("/proc/%d/ns/mnt", cmd.Process.Pid))
			if err != nil {
				_ = cmd.Process.Kill()
				_ = ptmx.Close()
				_ = cmd.Wait()
				return nil, err
			}
			return &terminalPTY{ptmx: ptmx, cmd: cmd, namespace: namespace}, nil
		}
		if !namespaceUnavailable(err) {
			return nil, err
		}
		cmd = makeCommand()
	}
	ptmx, err := pty.StartWithSize(cmd, size)
	if err != nil {
		return nil, fmt.Errorf("启动 PTY 失败: %w", err)
	}

	return &terminalPTY{ptmx: ptmx, cmd: cmd}, nil
}

// 与 SSH Adapter 嵌入同一启动脚本；不包含用户输入或凭据。
//
//go:embed shell-init.sh
var isolatedShellCommand string

func (s *terminalPTY) writeInput(data []byte) error {
	if _, err := s.ptmx.Write(data); err != nil {
		return fmt.Errorf("写入 PTY 失败: %w", err)
	}
	return nil
}

func (s *terminalPTY) resize(cols, rows int) error {
	return pty.Setsize(s.ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

func (s *terminalPTY) close() {
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	s.finish()
}

func (s *terminalPTY) Read(buf []byte) (int, error)   { return s.ptmx.Read(buf) }
func (s *terminalPTY) outputStopped() <-chan struct{} { return nil }

func (s *terminalPTY) finish() int32 {
	s.wait.Do(func() {
		_ = s.ptmx.Close()
		_ = s.cmd.Wait()
		s.namespaceMu.Lock()
		if s.namespace != nil {
			_ = s.namespace.Close()
			s.namespace = nil
		}
		s.namespaceMu.Unlock()
		if s.cmd.ProcessState != nil {
			s.exitCode = int32(s.cmd.ProcessState.ExitCode())
		}
	})
	return s.exitCode
}
