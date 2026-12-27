package sshgate

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"golang.org/x/crypto/ssh"
)

const maxRemoteListeners = 8

// RFC 4254 section 7.1. Echo the requested address in forwarded-tcpip, even
// when the remote listener uses a normalized representation of that IP.
type listenRequest struct {
	Address string
	Port    uint32
}

func parseListenRequest(raw []byte) (listenRequest, netip.AddrPort, bool) {
	var req listenRequest
	if len(raw) > 128 || ssh.Unmarshal(raw, &req) != nil || req.Port == 0 || req.Port > 65535 {
		return req, netip.AddrPort{}, false
	}
	address := req.Address
	if address == "localhost" {
		address = "127.0.0.1"
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Zone() != "" || ip.Is4In6() || !(ip.IsUnspecified() || ip.IsLoopback() || ip.IsGlobalUnicast()) {
		return req, netip.AddrPort{}, false
	}
	return req, netip.AddrPortFrom(ip, uint16(req.Port)), true
}

type remoteListener struct {
	p        *peer
	request  listenRequest
	addr     netip.AddrPort
	id       string
	ctx      context.Context
	cancel   context.CancelFunc
	listener net.Listener
	once     sync.Once
	err      error
}

func (l *remoteListener) note() string {
	return "listener=" + l.id + " address=" + l.addr.String()
}

func (l *remoteListener) audit() channelAudit {
	return channelAudit{"ssh_gateway.listen", l.id, l.note()}
}

// The global request loop owns the map and replies in order. The accept
// workers can stop on their own if the underlying route goes away.
func (p *peer) remoteRequest(active map[netip.AddrPort]*remoteListener, req *ssh.Request) bool {
	r, addr, ok := parseListenRequest(req.Payload)
	if !ok {
		p.record("ssh_gateway.deny", "denied", "invalid_bind")
		return false
	}
	for key, l := range active {
		if l.ctx.Err() != nil {
			delete(active, key)
		}
	}
	if req.Type == "cancel-tcpip-forward" {
		l := active[addr]
		if l == nil || l.request != r {
			return false
		}
		delete(active, addr)
		return l.stop("cancelled") == nil
	}
	t := p.target.Load()
	if t == nil || active[addr] != nil || len(active) >= maxRemoteListeners || (!addr.Addr().IsLoopback() && !p.cfg.AllowExternalListen) {
		p.record("ssh_gateway.deny", "denied", "bind_denied address="+addr.String())
		return false
	}
	checkCtx, stop := context.WithTimeout(p.ctx, 3*time.Second)
	err := p.check(checkCtx)
	stop()
	if err != nil {
		p.close("revoked")
		return false
	}
	// Read the current confirmation for this exact route, including any
	// changes made since the transport was opened.
	route := *t
	if route.ConnectionID != 0 {
		ctx, cancel := context.WithTimeout(p.ctx, 3*time.Second)
		err = p.s.db.QueryRowContext(ctx, `SELECT gateway_ports,version::text FROM ssh_gateway_listener_policies
  WHERE connection_id=$1 AND binding=$2 AND gateway_ports<>''`, route.ConnectionID, route.Binding).Scan(&route.GatewayPorts, &route.policyVersion)
		cancel()
		if err != nil {
			p.record("ssh_gateway.deny", "denied", "unconfirmed_sshd")
			return false
		}
	}
	ctx, cancel := context.WithCancel(p.ctx)
	l := &remoteListener{p: p, request: r, addr: addr, id: uuid.NewString(), ctx: ctx, cancel: cancel}
	if err = p.auditOpen(l.audit()); err != nil {
		cancel()
		return false
	}
	target := gateterm.Target{HostID: route.HostID, ConnectionID: route.ConnectionID, Binding: route.Binding}
	l.listener, err = p.s.runtime.term.Listen(l.audit().withOperation(ctx), &p.User, target, route.GatewayPorts, addr.Addr().String(), int(addr.Port()), func(ctx context.Context, _ string, _ int) error {
		return p.checkListener(ctx, route)
	})
	if err != nil {
		cancel()
		p.auditClose(l.audit(), "failed", "reason=bind_failed")
		return false
	}
	// Publish only after the Agent or the remote sshd acknowledges the bind.
	saveCtx, done := context.WithTimeout(ctx, 3*time.Second)
	_, err = p.s.db.ExecContext(saveCtx, `INSERT INTO ssh_gateway_listeners(id,session_id,address,port) VALUES ($1,$2,$3,$4)`, l.id, p.id, addr.Addr().String(), int(addr.Port()))
	done()
	if err != nil || ctx.Err() != nil {
		_ = l.stop("registration_failed")
		return false
	}
	p.touch()
	active[addr] = l
	p.workers.Go(l.accept)
	return true
}

func (l *remoteListener) stop(reason string) error {
	l.once.Do(func() {
		// Explicit cancellation waits for remote confirmation. Parent cancellation
		// already interrupts the network operations on disconnect or revocation.
		l.err = l.listener.Close()
		l.cancel()
		ctx, stop := context.WithTimeout(context.WithoutCancel(l.ctx), 3*time.Second)
		defer stop()
		_, err := l.p.s.db.ExecContext(ctx, "DELETE FROM ssh_gateway_listeners WHERE id=$1", l.id)
		outcome := "succeeded"
		if l.err != nil || err != nil || reason == "registration_failed" {
			outcome = "failed"
			if err != nil {
				l.p.close("listener_cleanup_failed")
			}
		}
		l.p.auditClose(l.audit(), outcome, "reason="+reason)
	})
	return l.err
}

func (l *remoteListener) accept() {
	defer l.stop("listener_closed")
	p := l.p
	for {
		conn, err := l.listener.Accept()
		if err != nil {
			return
		}
		select {
		case <-l.ctx.Done():
			conn.Close()
			return
		case p.channels <- struct{}{}:
			p.workers.Go(func() {
				defer func() { <-p.channels }()
				defer conn.Close()
				l.forward(conn)
			})
		default:
			conn.Close()
			p.record("ssh_gateway.deny", "denied", l.note()+" reason=channel_limit")
		}
	}
}

func (l *remoteListener) forward(conn net.Conn) {
	addr, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok || addr.Port < 1 || addr.Port > 65535 || l.ctx.Err() != nil {
		return
	}
	p := l.p
	id := uuid.NewString()
	audit := channelAudit{"ssh_gateway.reverse", id, fmt.Sprintf("%s stream=%s peer=%s", l.note(), id, net.JoinHostPort(addr.IP.String(), strconv.Itoa(addr.Port)))}
	if p.auditOpen(audit) != nil {
		return
	}
	// Only one reply is possible. A non-responsive client cannot hold a slot
	// forever, even when other channels keep its transport active.
	deadline := time.AfterFunc(10*time.Second, func() { p.close("forward_timeout") })
	ch, requests, err := p.conn.OpenChannel("forwarded-tcpip", ssh.Marshal(directRequest{
		Host: l.request.Address, Port: l.request.Port, Origin: addr.IP.String(), OriginPort: uint32(addr.Port),
	}))
	deadline.Stop()
	if err != nil {
		p.auditClose(audit, "failed", "reason=client_rejected")
		return
	}
	p.relay(l.ctx, ch, requests, conn, audit)
}
