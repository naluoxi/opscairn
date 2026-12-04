package sshaccess

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const connectTimeout = 10 * time.Second

// 与 Agent 嵌入同一固定脚本；只在目标机执行，不调用本机 Shell。
//
//go:embed shell-init.sh
var isolatedShellCommand string

// boundedConn 覆盖 TCP、SSH 握手和 PTY 初始化；取消时关闭底层连接。
func boundedConn(ctx context.Context, address string, port int) (net.Conn, func(), error) {
	deadline := time.Now().Add(connectTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn, err := (&net.Dialer{Deadline: deadline}).DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	if err != nil {
		return nil, nil, errors.New("SSH 网络连接失败")
	}
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return nil, nil, errors.New("设置 SSH 超时失败")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	return conn, func() { stop() }, nil
}

// HostKey 是 SSH 握手实际观察到的服务器身份，不包含登录凭据。
type HostKey struct {
	SHA256    string `json:"host_key_sha256"`
	Algorithm string `json:"host_key_algorithm"`
}

// HostKeyChange 在发送登录凭据前返回，供用户显式决定是否重新信任。
type HostKeyChange struct {
	Previous string `json:"previous_host_key_sha256"`
	HostKey
}

func (e *HostKeyChange) Error() string { return "SSH 服务器身份发生变化，连接已暂停" }

// Probe 自动协商服务器公钥，回调立即终止握手，不发送用户凭据。
// preferred 只调整优先级；服务器不再支持旧算法时仍能识别新的身份。
func Probe(ctx context.Context, address string, port int, preferred string) (*HostKey, error) {
	return probeWithDial(ctx, address, port, preferred, nil)
}

func probeWithDial(ctx context.Context, address string, port int, preferred string, dial dialFunc) (*HostKey, error) {
	if !validAddress(address, port) {
		return nil, ErrInvalid
	}
	conn, stop, err := boundedDial(ctx, address, port, dial)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer stop()
	var observed *HostKey
	_, _, _, _ = ssh.NewClientConn(conn, net.JoinHostPort(address, strconv.Itoa(port)), &ssh.ClientConfig{
		User:              "host-key-probe",
		HostKeyAlgorithms: negotiatedHostKeyAlgorithms(preferred),
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			observed = &HostKey{SHA256: ssh.FingerprintSHA256(key), Algorithm: key.Type()}
			return errors.New("host key captured")
		},
	})
	if observed == nil {
		return nil, errors.New("无法读取 SSH 主机密钥")
	}
	return observed, nil
}

// Terminal 封装 SSH 会话；不使用本机 Shell、系统 SSH 或 POSIX API。
type Terminal struct {
	client    *ssh.Client
	session   *ssh.Session
	stdin     io.WriteCloser
	output    *io.PipeReader
	writer    *io.PipeWriter
	closeOnce sync.Once
	stop      func()
}

func openTerminal(ctx context.Context, c Connection, secret secretData, cols, rows int) (*Terminal, error) {
	return openTerminalWithDial(ctx, c, secret, cols, rows, nil)
}

func openTerminalWithDial(ctx context.Context, c Connection, secret secretData, cols, rows int, dial dialFunc) (*Terminal, error) {
	method, err := secret.authMethod(c.AuthType)
	if err != nil {
		return nil, err
	}
	conn, stop, err := boundedDial(ctx, c.Address, c.Port, dial)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			stop()
			conn.Close()
		}
	}()
	var keyChange *HostKeyChange
	cc, chans, reqs, err := ssh.NewClientConn(conn, net.JoinHostPort(c.Address, strconv.Itoa(c.Port)), &ssh.ClientConfig{
		User:              c.Username,
		HostKeyAlgorithms: negotiatedHostKeyAlgorithms(c.HostKeyAlgorithm),
		Auth:              []ssh.AuthMethod{method},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != c.HostKeySHA256 {
				keyChange = &HostKeyChange{Previous: c.HostKeySHA256, HostKey: HostKey{SHA256: ssh.FingerprintSHA256(key), Algorithm: key.Type()}}
				return errors.New("host key mismatch")
			}
			return nil
		},
	})
	if err != nil {
		if keyChange != nil {
			return nil, keyChange
		}
		return nil, errors.New("SSH 握手或认证失败")
	}
	client := ssh.NewClient(cc, chans, reqs)
	session, err := client.NewSession()
	if err != nil {
		client.Close()
		return nil, errors.New("创建 SSH 会话失败")
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		client.Close()
		return nil, errors.New("创建 SSH 输入流失败")
	}
	reader, writer := io.Pipe()
	session.Stdout, session.Stderr = writer, writer
	t := &Terminal{client: client, session: session, stdin: stdin, output: reader, writer: writer, stop: stop}
	if err := session.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{ssh.ECHO: 1}); err != nil {
		t.Close()
		return nil, errors.New("服务端拒绝 SSH PTY")
	}
	if err := session.Start(isolatedShellCommand); err != nil {
		t.Close()
		return nil, errors.New("服务端拒绝启动隔离历史的 SSH Shell")
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		t.Close()
		return nil, errors.New("设置 SSH 会话失败")
	}
	ok = true
	go func() {
		err := session.Wait()
		_ = writer.CloseWithError(err)
	}()
	return t, nil
}

func (t *Terminal) Read(p []byte) (int, error)  { return t.output.Read(p) }
func (t *Terminal) Write(p []byte) (int, error) { return t.stdin.Write(p) }
func (t *Terminal) Resize(cols, rows int) error {
	if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		return ErrInvalid
	}
	return t.session.WindowChange(rows, cols)
}
func (t *Terminal) Close() error {
	t.closeOnce.Do(func() {
		t.stop()
		_ = t.client.Close()
		_ = t.output.Close()
		_ = t.writer.Close()
		_ = t.stdin.Close()
		_ = t.session.Close()
	})
	return nil
}

// 固定公钥种类；RSA 只允许 SHA-2 签名，不启用已弃用的 ssh-rsa/SHA-1。
func hostKeyAlgorithms(algorithm string) []string {
	switch algorithm {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
		return []string{algorithm}
	case ssh.KeyAlgoRSA:
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	default:
		return nil
	}
}

// 自动协商安全算法；优先已记住的种类，避免同一服务器多把公钥造成误报。
func negotiatedHostKeyAlgorithms(preferred string) []string {
	out := append([]string{}, hostKeyAlgorithms(preferred)...)
	for _, algorithm := range []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA} {
		if algorithm != preferred {
			out = append(out, hostKeyAlgorithms(algorithm)...)
		}
	}
	return out
}

// Probe waits for an SSH protocol reply from the target, including a negative
// reply for unknown requests. It never writes a command into the shell.
func (t *Terminal) Probe(ctx context.Context) error {
	done := make(chan error, 1)
	go func() {
		_, _, err := t.client.SendRequest("keepalive@opscairn", true, nil)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = t.Close()
		return ctx.Err()
	}
}
