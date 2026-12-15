//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

const maxPrivateArtifactBytes = 16 * 1024

type privateShellResult struct {
	artifact     []byte
	exitCode     int
	outcomeKnown bool
	errorCode    string
	cancelled    bool
}

type privateCapture struct {
	data     []byte
	overflow bool
	err      error
}

// Normal output is discarded before it can enter a Shell snapshot or a job.
// FD3 is the only captured output and is returned to the management encryptor.
func runPrivateShell(ctx context.Context, cwd, command string, secret []byte) privateShellResult {
	return runIsolatedShell(ctx, cwd, command, secret, false)
}

func runIsolatedShell(ctx context.Context, cwd, command string, secret []byte, input bool) privateShellResult {
	result := privateShellResult{exitCode: -1, outcomeKnown: true}
	if ctx.Err() != nil {
		result.errorCode = "private_execution_not_started"
		return result
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		result.errorCode = "private_execution_not_started"
		return result
	}
	defer reader.Close()
	defer writer.Close()
	cmd := privateShellCommand(command)
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	cmd.ExtraFiles = []*os.File{writer}
	cmd.WaitDelay = time.Second
	// Preserve application configuration, excluding shell startup and loader
	// controls that could run before the sealed command in this isolated child.
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "ENV", "BASH_ENV", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH", "OPSCAIRN_GENERATED_SECRET", "OPSCAIRN_USERNAME", "OPSCAIRN_PASSWORD", "OPSCAIRN_TOKEN":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	if input {
		fields, ok := execution.DecodePrivateInput(secret)
		if !ok {
			result.errorCode = "private_input_invalid"
			return result
		}
		if fields.Token != "" {
			cmd.Env = append(cmd.Env, "OPSCAIRN_TOKEN="+fields.Token)
		} else {
			cmd.Env = append(cmd.Env, "OPSCAIRN_USERNAME="+fields.Username, "OPSCAIRN_PASSWORD="+fields.Password)
		}
	} else {
		cmd.Env = append(cmd.Env, "OPSCAIRN_GENERATED_SECRET="+string(secret))
	}
	// A nil stdin gives this independent process EOF, never the persistent
	// Shell's command-control stream.
	if err := cmd.Start(); err != nil {
		result.errorCode = "private_execution_not_started"
		return result
	}
	_ = writer.Close()
	captured := make(chan privateCapture, 1)
	go func() {
		capture := privateCapture{data: make([]byte, 0, maxPrivateArtifactBytes)}
		var chunk [4096]byte
		defer clear(chunk[:])
		for {
			n, err := reader.Read(chunk[:])
			if n > 0 && !input && !capture.overflow {
				if len(capture.data)+n > maxPrivateArtifactBytes {
					capture.overflow = true
					clear(capture.data)
					capture.data = nil
				} else {
					capture.data = append(capture.data, chunk[:n]...)
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					capture.err = err
				}
				captured <- capture
				return
			}
		}
	}()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err = <-waited:
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		err = <-waited
		result.cancelled = true
		result.outcomeKnown = false
		result.errorCode = "private_execution_cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.errorCode = "private_execution_timeout"
		}
	}
	// Do not leave background descendants retaining the private descriptor.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if cmd.ProcessState != nil {
		result.exitCode = cmd.ProcessState.ExitCode()
		if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			result.exitCode = 128 + int(status.Signal())
		}
	}
	if err != nil && result.errorCode == "" {
		result.errorCode = "private_execution_failed"
	}
	var capture privateCapture
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case capture = <-captured:
	case <-timer.C:
		_ = reader.Close()
		capture = <-captured
		capture.err = os.ErrDeadlineExceeded
	}
	if capture.overflow || capture.err != nil {
		clear(capture.data)
		if result.errorCode == "" {
			result.errorCode = "private_output_unconfirmed"
			if capture.overflow {
				result.errorCode = "private_output_limit"
			}
		}
		return result
	}
	result.artifact = capture.data
	return result
}

func privateShellCommand(command string) *exec.Cmd {
	const shell = "/bin/sh"
	const busybox = "/bin/busybox"
	if runtime.GOOS == "linux" && os.Getuid() == os.Geteuid() && os.Getgid() == os.Getegid() {
		if target, err := filepath.EvalSymlinks(shell); err == nil && target == busybox {
			if info, err := os.Stat(busybox); err == nil && info.Mode().IsRegular() &&
				info.Mode()&(os.ModeSetuid|os.ModeSetgid) == 0 {
				// BusyBox ash has no -p. Explicit, non-login ash -c does not
				// source startup files or import shell functions or options.
				return exec.Command(busybox, "ash", "-c", command)
			}
		}
	}
	return exec.Command(shell, "-p", "-c", command)
}
