//go:build linux || darwin

package shellsession

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func Open(lifetime context.Context, cwd string) (*Session, error) {
	return openWithShell(lifetime, cwd, "/bin/sh")
}

func openWithShell(lifetime context.Context, cwd, shell string) (*Session, error) {
	if lifetime.Err() != nil || !filepath.IsAbs(cwd) || strings.ContainsRune(cwd, 0) {
		return nil, ErrInvalid
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return nil, ErrInvalid
	}
	s, err := newSession()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(shell)
	s.commandFrame = unixCommandFrame
	cmd.Dir = cwd
	// Do not execute inherited startup scripts in this non-interactive shell.
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "ENV=") && !strings.HasPrefix(entry, "BASH_ENV=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	control, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer writer.Close()
	s.readers = append(s.readers, control)
	cmd.ExtraFiles = []*os.File{writer}
	s.control = bufio.NewReader(control)
	s.stdin, err = cmd.StdinPipe()
	if err != nil {
		s.closeReaders()
		return nil, err
	}
	out, outWriter, err := os.Pipe()
	if err != nil {
		s.stdin.Close()
		s.closeReaders()
		return nil, err
	}
	defer outWriter.Close()
	cmd.Stdout = outWriter
	s.readers = append(s.readers, out)
	errout, errWriter, err := os.Pipe()
	if err != nil {
		s.stdin.Close()
		s.closeReaders()
		return nil, err
	}
	defer errWriter.Close()
	cmd.Stderr = errWriter
	s.readers = append(s.readers, errout)
	s.stdout, s.stderr = bufio.NewReader(out), bufio.NewReader(errout)
	if err := cmd.Start(); err != nil {
		s.stdin.Close()
		s.closeReaders()
		return nil, err
	}
	s.terminate = func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	s.watchProcess(lifetime, func() (int, bool) {
		_ = cmd.Wait()
		status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		return cmd.ProcessState.ExitCode(), ok && status.Exited() && !status.Signaled()
	})
	return s, nil
}

func unixCommandFrame(marker, command string) string {
	// Temporary redirections belong to eval, so variables/functions/CWD remain
	// in this shell while user input sees EOF and cannot write our control FD.
	// Do not put eval in a conditional: dash then suppresses genuine errexit.
	return "eval " + quote(command) + " </dev/null 3>&-\n__opscairn_status=$?\n" +
		"command printf '\\000%s\\000' " + quote(strings.Trim(marker, "\x00")) + "\n" +
		"command printf '\\000%s\\000' " + quote(strings.Trim(marker, "\x00")) + " >&2\n" +
		"command printf '%s\\000' \"$__opscairn_status\" >&3\n" +
		"command pwd -P >&3\n" +
		"command printf '\\000' >&3\n"
}
