package sshaccess

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSH 协议服务端是真实 TCP/SSH，PTY 在测试中模拟；不宣称真实系统命令已执行。
func testSSHServer(t *testing.T) (Connection, string, *atomic.Int32, <-chan [2]uint32) {
	t.Helper()
	_, hostPrivate, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPrivate)
	_, userPrivate, _ := ed25519.GenerateKey(rand.Reader)
	userSigner, _ := ssh.NewSignerFromKey(userPrivate)
	privateBlock, _ := ssh.MarshalPrivateKey(userPrivate, "test")
	privatePEM := string(pem.EncodeToMemory(privateBlock))
	var attempts atomic.Int32
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			attempts.Add(1)
			if c.User() == "tester" && string(password) == "test-password" {
				return nil, nil
			}
			return nil, ErrDenied
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			attempts.Add(1)
			if c.User() == "tester" && string(key.Marshal()) == string(userSigner.PublicKey().Marshal()) {
				return nil, nil
			}
			return nil, ErrDenied
		},
	}
	cfg.AddHostKey(hostSigner)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var connections []net.Conn
	var wg sync.WaitGroup
	windows := make(chan [2]uint32, 10)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			connections = append(connections, conn)
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for request := range channels {
					if request.ChannelType() != "session" {
						_ = request.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					channel, reqs, err := request.Accept()
					if err != nil {
						return
					}
					go func() {
						defer channel.Close()
						for req := range reqs {
							switch req.Type {
							case "pty-req":
								_ = req.Reply(true, nil)
							case "window-change":
								var size struct{ Cols, Rows, Width, Height uint32 }
								if ssh.Unmarshal(req.Payload, &size) == nil {
									windows <- [2]uint32{size.Cols, size.Rows}
								}
							case "exec":
								var command struct{ Command string }
								if ssh.Unmarshal(req.Payload, &command) != nil || command.Command != isolatedShellCommand {
									_ = req.Reply(false, nil)
									continue
								}
								_ = req.Reply(true, nil)
								go func() { _, _ = io.Copy(channel, channel) }()
							default:
								_ = req.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		lis.Close()
		mu.Lock()
		for _, c := range connections {
			c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	addr := lis.Addr().(*net.TCPAddr)
	return Connection{Address: "127.0.0.1", Port: addr.Port, Username: "tester", HostKeySHA256: ssh.FingerprintSHA256(hostSigner.PublicKey()), HostKeyAlgorithm: ssh.KeyAlgoED25519}, privatePEM, &attempts, windows
}

func TestSSHTransport(t *testing.T) {
	connection, key, attempts, windows := testSSHServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	observed, err := Probe(ctx, connection.Address, connection.Port, "")
	if err != nil || observed.SHA256 != connection.HostKeySHA256 || observed.Algorithm != connection.HostKeyAlgorithm || attempts.Load() != 0 {
		t.Fatalf("探测应获取公钥而不认证: %v", err)
	}
	for _, tc := range []struct {
		kind   string
		secret secretData
	}{
		{"ssh_password", secretData{Password: "test-password"}},
		{"ssh_private_key", secretData{PrivateKey: key}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			connection.AuthType = tc.kind
			terminal, err := openTerminal(ctx, connection, tc.secret, 80, 24)
			if err != nil {
				t.Fatal(err)
			}
			defer terminal.Close()
			if _, err := terminal.Write([]byte("network-output")); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len("network-output"))
			if _, err := io.ReadFull(terminal, got); err != nil || string(got) != "network-output" {
				t.Fatal("SSH 字节流不一致", err)
			}
			if err := terminal.Resize(120, 40); err != nil {
				t.Fatal(err)
			}
			select {
			case size := <-windows:
				if size != [2]uint32{120, 40} {
					t.Fatal("窗口尺寸未传递")
				}
			case <-ctx.Done():
				t.Fatal("未收到窗口调整")
			}
		})
	}
	connection.AuthType = "ssh_password"
	before := attempts.Load()
	connection.HostKeySHA256 = "SHA256:wrong"
	connection.HostKeyAlgorithm = ssh.KeyAlgoRSA // 模拟旧算法也被移除。
	_, err = openTerminal(ctx, connection, secretData{Password: "test-password"}, 80, 24)
	var changed *HostKeyChange
	if !errors.As(err, &changed) || changed.SHA256 != observed.SHA256 || changed.Algorithm != observed.Algorithm || attempts.Load() != before {
		t.Fatal("主机密钥或算法变化未在认证前返回新身份", err)
	}
	connection.HostKeySHA256 = observed.SHA256
	if _, err := openTerminal(ctx, connection, secretData{Password: "wrong"}, 80, 24); err == nil {
		t.Fatal("错误密码被接受")
	}
	if _, err := openTerminal(ctx, connection, secretData{PrivateKey: "bad"}, 80, 24); err == nil {
		t.Fatal("错误凭据类型被接受")
	}

	cancelCtx, stop := context.WithCancel(ctx)
	terminal, err := openTerminal(cancelCtx, connection, secretData{Password: "test-password"}, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	stop()
	done := make(chan error, 1)
	go func() { _, err := terminal.Read(make([]byte, 1)); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("取消未中断读取")
		}
	case <-ctx.Done():
		t.Fatal("SSH 取消未释放连接")
	}
}

func TestSSHHandshakeTimeout(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := lis.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = Probe(ctx, "127.0.0.1", lis.Addr().(*net.TCPAddr).Port, ssh.KeyAlgoED25519)
	if err == nil {
		t.Fatal("无响应的 SSH 握手未超时")
	}
	select {
	case c := <-accepted:
		c.Close()
	default:
	}
}

func TestEncryptedPrivateKey(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKeyWithPassphrase(key, "test", []byte("key-passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	secret := secretData{PrivateKey: string(pem.EncodeToMemory(block)), Passphrase: "key-passphrase"}
	if _, err := secret.authMethod("ssh_private_key"); err != nil {
		t.Fatal(err)
	}
	secret.Passphrase = "wrong"
	if _, err := secret.authMethod("ssh_private_key"); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Fatal("私钥口令错误未被安全拒绝")
	}
}
