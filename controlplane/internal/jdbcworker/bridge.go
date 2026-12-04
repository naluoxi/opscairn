package jdbcworker

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net"
	"sync"
	"time"
)

// socketBridge carries bytes only to a backend-owned dialer. A client cannot
// supply a destination. Each Open gets its own port, token and lifetime,
// including the driver's additional KILL QUERY connection.
type socketBridge struct {
	listener net.Listener
	ctx      context.Context
	cancel   context.CancelFunc
	token    [32]byte
	mu       sync.Mutex
	streams  map[net.Conn]struct{}
	slots    chan struct{}
	dial     func(context.Context) (net.Conn, error)
	socks    *socksTarget
}

func newSocketBridge(lifetime context.Context, dial func(context.Context) (net.Conn, error), socks *socksTarget) (*socketBridge, error) {
	if lifetime.Err() != nil || dial == nil {
		return nil, ErrUnavailable
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithCancel(lifetime)
	b := &socketBridge{
		listener: listener,
		ctx:      ctx,
		cancel:   cancel,
		streams:  make(map[net.Conn]struct{}),
		slots:    make(chan struct{}, 4),
		dial:     dial,
		socks:    socks,
	}
	if _, err := rand.Read(b.token[:]); err != nil {
		listener.Close()
		cancel()
		return nil, ErrUnavailable
	}
	go func() {
		<-ctx.Done()
		listener.Close()
		b.mu.Lock()
		defer b.mu.Unlock()
		for conn := range b.streams {
			conn.Close()
		}
	}()
	go b.serve()
	return b, nil
}

func (b *socketBridge) track(conn net.Conn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ctx.Err() != nil {
		conn.Close()
		return false
	}
	b.streams[conn] = struct{}{}
	return true
}

func (b *socketBridge) untrack(conn net.Conn) {
	conn.Close()
	b.mu.Lock()
	delete(b.streams, conn)
	b.mu.Unlock()
}

func (b *socketBridge) serve() {
	for {
		conn, err := b.listener.Accept()
		if err != nil {
			b.cancel()
			return
		}
		select {
		case b.slots <- struct{}{}:
			if b.track(conn) {
				go b.forward(conn)
			} else {
				<-b.slots
			}
		default:
			conn.Close()
		}
	}
}

func (b *socketBridge) forward(local net.Conn) {
	defer func() { b.untrack(local); <-b.slots }()
	_ = local.SetDeadline(time.Now().Add(5 * time.Second))
	if b.socks != nil {
		if err := b.authenticateSOCKS(local); err != nil {
			return
		}
	} else {
		var hello [36]byte
		if _, err := io.ReadFull(local, hello[:]); err != nil || string(hello[:4]) != "OCJB" || subtle.ConstantTimeCompare(hello[4:], b.token[:]) != 1 {
			return
		}
	}
	// Cancel admission on timeout without shortening the established stream's
	// lifetime. gateway.Dial also uses this context for its in-flight ACL watch.
	ctx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	timer := time.AfterFunc(5*time.Second, cancel)
	remote, err := b.dial(ctx)
	timer.Stop()
	if err != nil {
		return
	}
	if !b.track(remote) {
		return
	}
	defer b.untrack(remote)
	if ctx.Err() != nil {
		return
	}
	ack := []byte{1}
	if b.socks != nil {
		ack = []byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	}
	if _, err := local.Write(ack); err != nil {
		return
	}
	_ = local.SetDeadline(time.Time{})
	finished := make(chan struct{}, 1)
	go func() {
		_, err := io.Copy(remote, local)
		if half, ok := remote.(interface{ CloseWrite() error }); err == nil && ok {
			_ = half.CloseWrite()
		} else {
			remote.Close()
		}
		finished <- struct{}{}
	}()
	_, err = io.Copy(local, remote)
	if half, ok := local.(interface{ CloseWrite() error }); err == nil && ok {
		_ = half.CloseWrite()
	} else {
		local.Close()
	}
	// The remote has finished; do not retain a blocked upload goroutine.
	local.Close()
	remote.Close()
	<-finished
}

// OpenAuthorized never falls back to a Java direct connection. It does not
// grant access: the owning service supplies the already-bound dialer and must
// recheck its original user, login, resource and revision throughout lifetime.
func (r *Runtime) OpenAuthorized(ctx, lifetime context.Context, releaseID string, options OpenOptions, dial func(context.Context) (net.Conn, error)) (*Session, error) {
	if options.Engine != "mysql" && options.Engine != "mariadb" && options.Engine != "oracle" && options.Engine != "postgres" {
		return nil, ErrProtocol
	}
	var target *socksTarget
	if options.Engine == "oracle" {
		target = &socksTarget{host: options.Host, port: options.Port}
	}
	bridge, err := newSocketBridge(lifetime, dial, target)
	if err != nil {
		return nil, err
	}
	port := bridge.listener.Addr().(*net.TCPAddr).Port
	session, err := r.open(ctx, releaseID, options, port, hex.EncodeToString(bridge.token[:]))
	if err != nil {
		bridge.cancel()
		return nil, err
	}
	session.closeTransport = bridge.cancel
	go func() {
		select {
		case <-session.Done():
			bridge.cancel()
		case <-bridge.ctx.Done():
		}
	}()
	return session, nil
}
