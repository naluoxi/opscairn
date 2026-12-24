package gateterm

import (
	"context"
	"errors"
	"net"
	"sync"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

var (
	ErrAgentReverse = errors.New("Agent 离线或不支持反向 TCP 转发，请检查连接并升级 Agent")
	ErrGatewayPorts = sshaccess.ErrGatewayPorts
)

// Listen requests a fixed numeric endpoint on the selected host. For SSH,
// gatewayPorts must be an administrator's confirmation for this trust version.
// check must revalidate that confirmation and any credential restrictions.
func (s *Service) Listen(ctx context.Context, actor *auth.User, target Target, gatewayPorts, address string, port int, check func(context.Context, string, int) error) (net.Listener, error) {
	addr, err := tcpstream.ReverseAddr(address, port)
	if err != nil || addr.IP.String() != address || actor == nil || check == nil {
		return nil, authz.ErrDenied
	}
	f := &forwarder{service: s, actor: *actor, target: target, check: check}
	validate := func(ctx context.Context) error { return check(ctx, address, port) }
	var remote net.Listener
	session, release, err := s.begin(ctx, &f.actor, target, validate, func(ctx context.Context) error {
		var openErr error
		if target.ConnectionID == 0 {
			if s.hub == nil || !s.hub.SupportsReverseTunnel(target.Binding) {
				return ErrAgentReverse
			}
			remote, openErr = s.hub.ListenTCP(ctx, target.Binding, address, port)
		} else {
			if s.saved == nil {
				return authz.ErrDenied
			}
			remote, openErr = s.saved.ListenForwardTCP(ctx, &f.actor, target.HostID, target.ConnectionID, target.Binding, gatewayPorts, address, port, f.authorize)
		}
		return openErr
	})
	if err != nil {
		if remote != nil {
			remote.Close()
		}
		return nil, err
	}
	l := &reverseListener{Listener: remote, release: sync.OnceFunc(release), loopback: addr.IP.IsLoopback(), verify: func() error {
		return s.verify(session, &f.actor, target, validate)
	}}
	context.AfterFunc(session, func() { l.Close() })
	return l, nil
}

type reverseListener struct {
	net.Listener
	release  func()
	verify   func() error
	loopback bool
	once     sync.Once
	err      error
}

func (l *reverseListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		l.Close()
		return nil, err
	}
	// An unexpected non-loopback source is evidence of an unsafe binding.
	// Never relay such a connection, even if a prior confirmation was valid.
	peer, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok || l.loopback && !peer.IP.IsLoopback() {
		err = authz.ErrDenied
	} else {
		err = l.verify()
	}
	if err != nil {
		// Stop previously accepted streams immediately on failed admission.
		l.release()
		l.Close()
		c.Close()
		return nil, err
	}
	return c, nil
}

func (l *reverseListener) Close() error {
	l.once.Do(func() {
		// Allow an explicit cancellation to receive the remote unbind reply.
		// Revocation cancels the underlying transport independently.
		l.err = l.Listener.Close()
		l.release()
	})
	return l.err
}
