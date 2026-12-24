package gateterm

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

var ErrAgentHalfClose = errors.New("Agent 离线或不支持 TCP 半关闭，请检查连接并升级 Agent")

// Forwarder grants no shell, host credential or generic SSH client. Each dial
// owns a separate connection. Its context covers the full stream lifetime.
type Forwarder interface {
	DialContext(ctx context.Context, address string, port int) (net.Conn, error)
}

type forwarder struct {
	service *Service
	actor   auth.User
	target  Target
	check   func(context.Context, string, int) error
}

// Forward binds one route to a live, endpoint-specific forwarding policy.
// The policy may be called concurrently during admission and revocation.
func (s *Service) Forward(actor *auth.User, target Target, check func(context.Context, string, int) error) (Forwarder, error) {
	if actor == nil || actor.ID <= 0 || check == nil || target.HostID <= 0 || target.ConnectionID < 0 || target.Binding == "" ||
		(target.ConnectionID == 0 && s.hub == nil) || (target.ConnectionID != 0 && s.saved == nil) {
		return nil, authz.ErrDenied
	}
	return &forwarder{service: s, actor: *actor, target: target, check: check}, nil
}

func (f *forwarder) authorize(ctx context.Context, address string, port int) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := f.check(ctx, address, port); err != nil {
		return err
	}
	if _, err := f.service.boundHost(ctx, f.target); err != nil {
		return err
	}
	return ctx.Err()
}

// Destination normalizes a requested address before audit and dialing.
// No DNS lookup or network connection ever occurs on the Panel here.
func Destination(address string, port int) (string, error) {
	if address == "localhost" {
		address = "127.0.0.1"
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Zone() != "" || port < 1 || port > 65535 {
		return "", authz.ErrDenied
	}
	ip = ip.Unmap()
	if !ip.IsLoopback() && !ip.IsGlobalUnicast() {
		return "", authz.ErrDenied
	}
	return ip.String(), nil
}

func (f *forwarder) DialContext(ctx context.Context, address string, port int) (net.Conn, error) {
	address, err := Destination(address, port)
	if err != nil {
		return nil, err
	}
	var conn net.Conn
	check := func(ctx context.Context) error { return f.check(ctx, address, port) }
	session, release, err := f.service.begin(ctx, &f.actor, f.target, check, func(ctx context.Context) error {
		var dialErr error
		if f.target.ConnectionID == 0 {
			if !f.service.hub.SupportsTunnelHalfClose(f.target.Binding) {
				return ErrAgentHalfClose
			}
			// Admission also checks the capability of the actual connection
			// generation, in case the Agent just reconnected.
			conn, dialErr = f.service.hub.DialTCPHalfClose(ctx, f.target.Binding, address, port)
		} else {
			conn, dialErr = f.service.saved.DialForwardTCP(ctx, &f.actor, f.target.HostID, f.target.ConnectionID, f.target.Binding, address, port, f.authorize)
		}
		return dialErr
	})
	if err != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, err
	}
	stream := &forwardConn{Conn: conn, release: release}
	context.AfterFunc(session, func() { stream.Close() })
	return stream, nil
}

type forwardConn struct {
	net.Conn
	release func()
	once    sync.Once
	err     error
}

func (c *forwardConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}

func (c *forwardConn) Close() error {
	c.once.Do(func() {
		c.release()
		c.err = c.Conn.Close()
	})
	return c.err
}
