package agentapi

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

const reverseOpenTimeout = 10 * time.Second

// The owner cancels the listener and all accepted/pending sockets together.
// Only the authenticated ReverseListen handler publishes ready and stopped.
type reverseListener struct {
	ctx       context.Context
	cancel    context.CancelFunc
	addr      *net.TCPAddr
	ready     chan struct{}
	incoming  chan *reverseConn
	stopped   chan struct{}
	confirmed bool // read after stopped closes
}

type reverseConn struct {
	*tcpstream.Conn
	local, peer *net.TCPAddr
}

func (c *reverseConn) LocalAddr() net.Addr  { return c.local }
func (c *reverseConn) RemoteAddr() net.Addr { return c.peer }
func (l *reverseListener) Addr() net.Addr   { return l.addr }

func (l *reverseListener) Accept() (net.Conn, error) {
	for {
		select {
		case <-l.ctx.Done():
			return nil, net.ErrClosed
		case c := <-l.incoming:
			if l.ctx.Err() != nil {
				c.Close()
				return nil, net.ErrClosed
			}
			select {
			case <-c.Done():
				continue
			default:
				return c, nil
			}
		}
	}
}

func (l *reverseListener) Close() error {
	l.cancel()
	// Distinguish an acknowledged unbind from network loss. The Agent also
	// enforces its own lease, even if the shutdown handshake cannot complete.
	select {
	case <-l.stopped:
		if l.confirmed {
			return nil
		}
	case <-time.After(3 * time.Second):
	}
	return errors.New("Agent 未确认关闭 TCP 监听")
}

func (h *Hub) SupportsReverseTunnel(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c := h.conns[agentID]
	return c != nil && c.reverseCapable
}

// ListenTCP binds an explicitly authorized address on the Agent. The caller
// must authorize the bind and each accepted connection, and cancel ctx on
// revocation. The context covers the listener's entire lifetime.
func (h *Hub) ListenTCP(ctx context.Context, agentID, address string, port int) (net.Listener, error) {
	addr, err := tcpstream.ReverseAddr(address, port)
	if err != nil {
		return nil, err
	}
	lifetime, cancel := context.WithCancel(ctx)
	l := &reverseListener{ctx: lifetime, cancel: cancel, addr: addr, ready: make(chan struct{}), incoming: make(chan *reverseConn), stopped: make(chan struct{})}
	ticket := &agentv1.ReverseTicket{SessionId: rand.Text(), Token: rand.Text()}
	admitCtx, stop := context.WithTimeout(lifetime, 3*time.Second)
	err = h.withActiveAgent(admitCtx, agentID, func(c *agentConn) error {
		h.mu.Lock()
		ok := h.conns[agentID] == c && c.reverseCapable && h.reserveTunnelLocked(ticket.SessionId, &pendingTunnel{
			agent: c, token: ticket.Token, listener: l, ctx: lifetime, cancel: cancel,
		})
		h.mu.Unlock()
		if !ok {
			return errors.New("Agent 不支持反向 TCP 转发或通道已满")
		}
		return c.sendCtrlContext(admitCtx, &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_ReverseListen{ReverseListen: ticket}})
	})
	stop()
	if err != nil {
		cancel()
		return nil, err
	}
	select {
	case <-l.ready:
		if lifetime.Err() == nil {
			return l, nil
		}
	case <-time.After(reverseOpenTimeout):
		cancel()
		return nil, context.DeadlineExceeded
	case <-lifetime.Done():
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, errors.New("Agent 未能建立 TCP 监听，请检查地址、端口占用和权限")
}

// A child gets a fresh one-use Tunnel ticket. The peer address is metadata
// only; neither side dials it. Unclaimed sockets cannot pin an admission slot.
func (h *Hub) reverseChild(owner *pendingTunnel, peer *net.TCPAddr) *agentv1.ReverseListenResponse {
	ticket := &agentv1.ReverseTicket{SessionId: rand.Text(), Token: rand.Text()}
	ctx, cancel := context.WithCancel(owner.ctx)
	pending := &pendingTunnel{agent: owner.agent, token: ticket.Token, ctx: ctx, cancel: cancel, ready: make(chan *tcpstream.Conn, 1)}
	h.mu.Lock()
	ok := h.conns[owner.agent.agentID] == owner.agent && h.upgrading[owner.agent.agentID] == "" && h.reserveTunnelLocked(ticket.SessionId, pending)
	h.mu.Unlock()
	if !ok {
		cancel()
		return tcpstream.ReverseResponse(agentv1.ReverseListenResponse_SIGNAL_BUSY)
	}
	go owner.listener.awaitChild(pending, peer)
	return tcpstream.ReverseChild(ticket)
}

func (l *reverseListener) awaitChild(p *pendingTunnel, peer *net.TCPAddr) {
	deadline := time.NewTimer(reverseOpenTimeout)
	defer deadline.Stop()
	select {
	case conn, ok := <-p.ready:
		if ok {
			select {
			case l.incoming <- &reverseConn{Conn: conn, local: l.addr, peer: peer}:
				return // the caller now owns this child
			case <-p.ctx.Done():
			case <-deadline.C:
			}
		}
	case <-p.ctx.Done():
	case <-deadline.C:
	}
	p.cancel()
}
