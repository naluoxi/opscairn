package sshaccess

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"golang.org/x/crypto/ssh"
)

var ErrGatewayPorts = errors.New("请先确认目标 SSH 服务的 GatewayPorts 设置与所选监听地址兼容")

// RFC 4254, sections 7.1 and 7.2. Use the literal IP for both requests.
// The server's acknowledgment contains no evidence of the actual bind address.
type listenRequest struct {
	Address string
	Port    uint32
}

type forwardedTCP struct {
	Address    string
	Port       uint32
	Origin     string
	OriginPort uint32
}

func permitsListen(mode, address string) bool {
	switch mode {
	case "no":
		return address == "127.0.0.1" || address == "::1"
	case "clientspecified":
		return true
	default:
		// In particular "yes" can silently turn loopback into a wildcard.
		return false
	}
}

// ListenForwardTCP uses native remote forwarding on one dedicated, pinned
// connection. It never executes a command or bypasses the server's PermitListen.
func (s *Service) ListenForwardTCP(ctx context.Context, actor *auth.User, host, id idgen.ID, binding, gatewayPorts, address string, port int, grant func(context.Context, string, int) error) (net.Listener, error) {
	addr, err := tcpstream.ReverseAddr(address, port)
	if err != nil || addr.IP.String() != address || grant == nil {
		return nil, ErrInvalid
	}
	if !permitsListen(gatewayPorts, address) {
		return nil, ErrGatewayPorts
	}
	client, err := s.boundClient(ctx, actor, host, id, binding, "ssh.forward", func(ctx context.Context) error { return grant(ctx, address, port) })
	if err != nil {
		return nil, err
	}
	return bindSSH(client, addr.AddrPort())
}

func bindSSH(client *ssh.Client, addr netip.AddrPort) (net.Listener, error) {
	l := &sshListener{
		client: client, addr: addr, request: ssh.Marshal(listenRequest{addr.Addr().String(), uint32(addr.Port())}),
		pending: make(chan ssh.NewChannel, 8), done: make(chan struct{}),
	}
	go l.collect(client.HandleChannelOpen("forwarded-tcpip"))
	if !l.requestForward("tcpip-forward", connectTimeout) {
		client.Close()
		return nil, errors.New("SSH 监听失败，请检查地址、端口、AllowTcpForwarding 和 PermitListen")
	}
	go l.keepalive()
	return l, nil
}

type sshListener struct {
	client  *ssh.Client
	addr    netip.AddrPort
	request []byte
	pending chan ssh.NewChannel
	done    chan struct{}
	once    sync.Once
	err     error
}

func (l *sshListener) Addr() net.Addr { return net.TCPAddrFromAddrPort(l.addr) }

func (l *sshListener) requestForward(name string, timeout time.Duration) bool {
	deadline := time.AfterFunc(timeout, func() { l.client.Close() })
	ok, _, err := l.client.SendRequest(name, true, l.request)
	return deadline.Stop() && err == nil && ok
}

// A stalled consumer must not block delivery of the global cancellation reply.
// Bound the backlog and keep servicing channel opens until transport shutdown.
func (l *sshListener) collect(in <-chan ssh.NewChannel) {
	defer close(l.pending)
	for ch := range in {
		select {
		case <-l.done:
			continue
		case l.pending <- ch:
		default:
			_ = ch.Reject(ssh.ResourceShortage, "remote forwarding backlog full")
		}
	}
}

func (l *sshListener) keepalive() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-ticker.C:
			deadline := time.AfterFunc(5*time.Second, func() { l.client.Close() })
			_, _, err := l.client.SendRequest("keepalive@opscairn", true, nil)
			if !deadline.Stop() || err != nil {
				l.client.Close()
				return
			}
		}
	}
}

func (l *sshListener) origin(payload []byte) (*net.TCPAddr, error) {
	var m forwardedTCP
	if ssh.Unmarshal(payload, &m) != nil || m.Port != uint32(l.addr.Port()) || m.OriginPort < 1 || m.OriginPort > 65535 {
		return nil, ErrInvalid
	}
	// A wildcard may be reported as the actual local IP. Never widen the
	// approved address family or accept a different explicitly bound address.
	want := l.addr.Addr()
	got, err := netip.ParseAddr(m.Address)
	if err != nil || got.Zone() != "" || got.Is4In6() || got.Is4() != want.Is4() || !want.IsUnspecified() && got != want {
		return nil, ErrInvalid
	}
	ip, err := netip.ParseAddr(m.Origin)
	if err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || ip.Unmap().Is4() != want.Is4() {
		return nil, ErrInvalid
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip.Unmap(), uint16(m.OriginPort))), nil
}

func (l *sshListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case req, ok := <-l.pending:
		if !ok {
			return nil, net.ErrClosed
		}
		peer, err := l.origin(req.ExtraData())
		if err != nil {
			_ = req.Reject(ssh.Prohibited, "unexpected forwarding endpoint")
			return nil, err
		}
		channel, requests, err := req.Accept()
		if err != nil {
			return nil, err
		}
		go ssh.DiscardRequests(requests)
		go io.Copy(io.Discard, channel.Stderr())
		return &forwardedConn{Channel: channel, local: net.TCPAddrFromAddrPort(l.addr), remote: peer}, nil
	}
}

func (l *sshListener) Close() error {
	l.once.Do(func() {
		close(l.done)
		if !l.requestForward("cancel-tcpip-forward", 3*time.Second) {
			l.err = errors.New("SSH 服务未确认取消 TCP 监听")
		}
		l.client.Close()
	})
	return l.err
}

// As with ssh.Client.ListenTCP, deadlines are not available on a single
// channel. The containing listener owns cancellation of every accepted stream.
type forwardedConn struct {
	ssh.Channel
	local, remote *net.TCPAddr
}

func (c *forwardedConn) LocalAddr() net.Addr            { return c.local }
func (c *forwardedConn) RemoteAddr() net.Addr           { return c.remote }
func (*forwardedConn) SetDeadline(time.Time) error      { return errors.ErrUnsupported }
func (*forwardedConn) SetReadDeadline(time.Time) error  { return errors.ErrUnsupported }
func (*forwardedConn) SetWriteDeadline(time.Time) error { return errors.ErrUnsupported }
