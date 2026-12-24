package gateway

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"golang.org/x/crypto/ssh"
)

func (s *Service) dial(ctx context.Context, p Path, address string, port int) (net.Conn, error) {
	if p.Agent != 0 && s.hub == nil {
		return nil, ErrInvalid
	}
	select {
	case s.slots <- struct{}{}:
	default:
		return nil, errors.New("网关并发通道已满")
	}
	release := func() { <-s.slots }
	var conn net.Conn
	var err error
	if p.Agent != 0 {
		var agent string
		agent, err = s.agent(ctx, p.Agent)
		if err == nil {
			if before, ok := ctx.Value(agentAuditKey{}).(agentAudit); ok {
				err = before(agent)
			}
		}
		if err == nil {
			conn, err = s.hub.DialTCP(ctx, agent, address, port)
		}
	} else {
		conn, err = s.dialSSH(ctx, p.SSH, address, port)
	}
	if err != nil {
		release()
		return nil, err
	}
	return &ownedConn{Conn: conn, release: release}, nil
}

type ownedConn struct {
	net.Conn
	release func()
	once    sync.Once
}

func (c *ownedConn) Close() error {
	c.once.Do(func() {
		c.Conn.Close()
		c.release()
	})
	return nil
}
func (c *ownedConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}

func (s *Service) dialSSH(ctx context.Context, id idgen.ID, address string, port int) (net.Conn, error) {
	client, err := s.ssh(ctx, id)
	if err != nil {
		if errors.Is(err, auth.ErrAuditUnavailable) || errors.Is(err, auth.ErrAuditInvalid) {
			return nil, err
		}
		return nil, errors.New("SSH 网关握手失败，请检查网关连接及主机指纹")
	}
	if !credentialAuditObserved(ctx) {
		client.Close()
		return nil, auth.ErrAuditInvalid
	}
	return DialDirectTCPIP(ctx, client, address, port)
}

// DialDirectTCPIP takes ownership of a dedicated SSH client and opens one
// previously authorized TCP channel. Close tears down the whole connection.
func DialDirectTCPIP(ctx context.Context, client *ssh.Client, address string, port int) (net.Conn, error) {
	// Deadline bounds channel-open even if the peer stops replying. Closing the
	// SSH client unblocks both channel admission and an outstanding keepalive.
	opening := time.AfterFunc(10*time.Second, func() { client.Close() })
	stop := context.AfterFunc(ctx, func() { client.Close() })
	conn, err := client.DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	opening.Stop()
	if err != nil {
		stop()
		client.Close()
		return nil, errors.New("SSH 网关无法访问目标 IP 和端口")
	}
	c := &sshConn{Conn: conn, client: client, stop: stop, done: make(chan struct{})}
	go c.keepalive()
	return tcpstream.FromConn(ctx, c), nil
}

type sshConn struct {
	net.Conn
	client *ssh.Client
	stop   func() bool
	done   chan struct{}
	once   sync.Once
}

func (c *sshConn) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.stop()
		c.client.Close()
		c.Conn.Close()
	})
	return nil
}
func (c *sshConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}
func (c *sshConn) keepalive() {
	c.keepaliveWithTiming(10*time.Second, 5*time.Second)
}

func (c *sshConn) keepaliveWithTiming(interval, replyTimeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	defer c.Close()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			result := make(chan error, 1)
			go func() {
				// A negative reply still proves peer liveness (e.g. Dropbear).
				_, _, err := c.client.SendRequest("keepalive@opscairn", true, nil)
				result <- err
			}()
			timeout := time.NewTimer(replyTimeout)
			select {
			case err := <-result:
				timeout.Stop()
				if err != nil {
					return
				}
			case <-timeout.C:
				return
			case <-c.done:
				timeout.Stop()
				return
			}
		}
	}
}
