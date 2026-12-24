//go:build !windows

package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func launchSSHExec(home, command string, files [3]*os.File) (sshChild, error) {
	args := []string{"-c", command}
	if command == "" {
		args = []string{"-s"}
	}
	cmd := exec.Command("/bin/sh", args...)
	cmd.Dir = home
	cmd.Stdin, cmd.Stdout, cmd.Stderr = files[0], files[1], files[2]
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Shell initialization files must not run before the requested command.
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "ENV=") && !strings.HasPrefix(item, "BASH_ENV=") {
			cmd.Env = append(cmd.Env, item)
		}
	}
	if err := cmd.Start(); err != nil {
		return sshChild{}, err
	}
	return sshChild{
		kill: func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) },
		wait: func() (uint32, error) {
			err := cmd.Wait()
			if cmd.ProcessState == nil {
				return 0, err
			}
			if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return 128 + uint32(status.Signal()), nil
			}
			if code := cmd.ProcessState.ExitCode(); code >= 0 {
				return uint32(code), nil
			}
			return 0, err
		},
	}, nil
}
