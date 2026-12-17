package sshaccess

import (
	"context"
	"errors"
	"net"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/proto/execution"
	"golang.org/x/crypto/ssh"
)

// This internal adapter is not an authorization or AI entry point. A future
// Operation must authorize/audit the sealed command and resolve credentials
// before invoking it. Never pass it an interactive terminal's client.
func runIndependentSSH(ctx context.Context, c Connection, secret secretData, cwd, command string, dial dialFunc) (execution.Result, error) {
	return runIndependentSSHObserved(ctx, c, secret, cwd, command, dial, nil)
}

func runIndependentSSHObserved(ctx context.Context, c Connection, secret secretData, cwd, command string, dial dialFunc, observe func(execution.Result)) (execution.Result, error) {
	result := execution.Result{ExitCode: -1, Notice: execution.SSHStateNotice}
	if !path.IsAbs(cwd) || strings.ContainsRune(cwd, 0) || command == "" || len(command) > 64*1024 || strings.ContainsRune(command, 0) {
		return result, ErrInvalid
	}
	method, err := secret.authMethod(c.AuthType)
	if err != nil {
		return result, err
	}
	conn, stop, err := boundedDial(ctx, c.Address, c.Port, dial)
	if err != nil {
		// The gateway rejected the dial before any SSH command could be sent.
		result.OutcomeKnown = errors.Is(err, agentapi.ErrAgentUpdating)
		return result, err
	}
	defer stop()
	defer conn.Close()
	cc, channels, requests, err := ssh.NewClientConn(conn, net.JoinHostPort(c.Address, strconv.Itoa(c.Port)), &ssh.ClientConfig{
		User:              c.Username,
		Auth:              []ssh.AuthMethod{method},
		HostKeyAlgorithms: negotiatedHostKeyAlgorithms(c.HostKeyAlgorithm),
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != c.HostKeySHA256 {
				return errors.New("SSH identity changed")
			}
			return nil
		},
	})
	if err != nil {
		return result, errors.New("SSH 握手或认证失败，未派发执行")
	}
	client := ssh.NewClient(cc, channels, requests)
	defer client.Close()
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return result, err
	}
	session, err := client.NewSession()
	if err != nil {
		return result, errors.New("创建 SSH 执行会话失败")
	}
	defer session.Close()
	out, errout := &executionOutput{}, &executionOutput{}
	if observe != nil {
		report := func() {
			partial := execution.Result{ExitCode: -1, Notice: execution.SSHStateNotice}
			partial.Stdout, partial.Truncated = out.snapshot()
			var truncated bool
			partial.Stderr, truncated = errout.snapshot()
			partial.Truncated = partial.Truncated || truncated
			observe(partial)
		}
		out.onWrite, errout.onWrite = report, report
	}
	session.Stdout, session.Stderr = out, errout
	quote := func(value string) string {
		return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
	}
	// An explicit absolute directory is mandatory. Failed cd never falls through
	// to the user's HOME or executes the requested command.
	script := "CDPATH=; export CDPATH; cd -P " + quote(cwd) + " || exit 125\n" + command
	err = session.Run("exec /bin/sh -c " + quote(script))
	result.Stdout, result.Truncated = out.snapshot()
	var truncated bool
	result.Stderr, truncated = errout.snapshot()
	result.Truncated = result.Truncated || truncated
	if err == nil {
		result.ExitCode, result.OutcomeKnown = 0, true
		return result, nil
	}
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		result.ExitCode, result.OutcomeKnown = exit.ExitStatus(), true
		return result, nil
	}
	if ctx.Err() != nil {
		return result, errors.New("SSH 执行中断，结果未知；不会自动重试")
	}
	return result, errors.New("SSH 执行结果未知；不会自动重试")
}

type executionOutput struct {
	mu        sync.Mutex
	data      []byte
	truncated bool
	onWrite   func()
}

func (w *executionOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	n := min(len(p), 512*1024-len(w.data))
	w.data = append(w.data, p[:n]...)
	w.truncated = w.truncated || n < len(p)
	w.mu.Unlock()
	if w.onWrite != nil {
		w.onWrite()
	}
	return len(p), nil
}

func (w *executionOutput) snapshot() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.data), w.truncated
}
