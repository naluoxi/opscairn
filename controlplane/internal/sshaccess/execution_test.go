package sshaccess

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/proto/execution"
	"golang.org/x/crypto/ssh"
)

// Real loopback SSH protocol and real local shell; no system sshd or external
// asset is used. This verifies the adapter, not production authorization.
func executionSSHServer(t *testing.T) (Connection, *atomic.Int32) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SSH target fixture")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if string(password) != "fixture-password" {
			return nil, errors.New("denied")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var opened atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			opened.Add(1)
			go func() {
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go func() {
					_ = server.Wait()
					cancel()
				}()
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go func() {
						defer channel.Close()
						for request := range requests {
							if request.Type != "exec" {
								_ = request.Reply(false, nil)
								continue
							}
							var payload struct{ Command string }
							if ssh.Unmarshal(request.Payload, &payload) != nil {
								return
							}
							_ = request.Reply(true, nil)
							cmd := exec.CommandContext(ctx, "/bin/sh", "-c", payload.Command)
							cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
							err := cmd.Run()
							code := uint32(0)
							if err != nil {
								code = 1
								if cmd.ProcessState != nil {
									code = uint32(cmd.ProcessState.ExitCode())
								}
							}
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
							return
						}
					}()
				}
			}()
		}
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	number, _ := strconv.Atoi(port)
	return Connection{Address: host, Port: number, Username: "fixture", AuthType: "ssh_password", HostKeySHA256: ssh.FingerprintSHA256(signer.PublicKey())}, &opened
}

func TestIndependentSSHStateAndDirectoryGuard(t *testing.T) {
	c, opened := executionSSHServer(t)
	secret := secretData{Password: "fixture-password"}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first, err := runIndependentSSH(context.Background(), c, secret, dir, "export OC_SSH_STATE=first; cd /; printf '%s' \"$OC_SSH_STATE\"", nil)
	if err != nil || first.Stdout != "first" || first.StatePreserved || !first.OutcomeKnown || first.Notice != execution.SSHStateNotice {
		t.Fatalf("%+v %v", first, err)
	}
	second, err := runIndependentSSH(context.Background(), c, secret, dir, "printf '%s:' \"${OC_SSH_STATE-unset}\"; pwd -P", nil)
	if err != nil || strings.TrimSpace(second.Stdout) != "unset:"+dir || opened.Load() != 2 {
		t.Fatalf("%+v connections=%d err=%v", second, opened.Load(), err)
	}
	marker := filepath.Join(dir, "must-not-exist")
	third, err := runIndependentSSH(context.Background(), c, secret, filepath.Join(dir, "missing"), "touch '"+marker+"'", nil)
	if err != nil || third.ExitCode != 125 || third.Notice == "" {
		t.Fatalf("%+v %v", third, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("command ran after cd failure")
	}
	c.HostKeySHA256 = "different"
	refused, err := runIndependentSSH(context.Background(), c, secret, dir, "true", nil)
	if err == nil || refused.Notice == "" || refused.OutcomeKnown {
		t.Fatalf("%+v %v", refused, err)
	}
}

func TestIndependentSSHCancelAndOutputLimit(t *testing.T) {
	c, _ := executionSSHServer(t)
	secret := secretData{Password: "fixture-password"}
	r, err := runIndependentSSH(context.Background(), c, secret, "/", "head -c 1100000 /dev/zero", nil)
	if err != nil || !r.Truncated || len(r.Stdout) != 512*1024 {
		t.Fatalf("bytes=%d truncated=%v err=%v", len(r.Stdout), r.Truncated, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	r, err = runIndependentSSH(ctx, c, secret, "/", "exec sleep 20", nil)
	if err == nil || r.OutcomeKnown || r.Notice == "" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestGatewayUpdateRejectsSSHBeforeDispatch(t *testing.T) {
	target := Connection{Address: "127.0.0.1", Port: 22, AuthType: "ssh_password", Username: "fixture"}
	dial := func(context.Context, string, int) (net.Conn, error) { return nil, agentapi.ErrAgentUpdating }
	result, err := runIndependentSSH(t.Context(), target, secretData{Password: "fixture"}, "/tmp", "true", dial)
	if !errors.Is(err, agentapi.ErrAgentUpdating) || !result.OutcomeKnown || result.ExitCode != -1 {
		t.Fatalf("pre-dispatch rejection: %+v %v", result, err)
	}
}
