package sshgate

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"golang.org/x/crypto/ssh"
)

type runtime struct {
	ctx     context.Context
	stop    context.CancelFunc
	vault   *credential.Vault
	hub     *agentapi.Hub
	term    *gateterm.Service
	workers sync.WaitGroup
	slots   chan struct{}
	pending chan struct{}
	live    sync.Map // session ID -> *peer

	apply                   sync.Mutex
	mu                      sync.Mutex
	version, state, failure string
	closeListener           func()
}

// Start is called once before serving HTTP. Only an explicitly enabled,
// database-backed configuration opens a TCP port.
func (s *Service) Start(parent context.Context, vault *credential.Vault, hub *agentapi.Hub, term *gateterm.Service) {
	ctx, stop := context.WithCancel(parent)
	r := &runtime{ctx: ctx, stop: stop, vault: vault, hub: hub, term: term, slots: make(chan struct{}, 512), pending: make(chan struct{}, 64)}
	s.runtime = r
	r.workers.Go(func() {
		refresh := time.NewTicker(2 * time.Second)
		defer refresh.Stop()
		cleanup := time.NewTicker(time.Minute)
		defer cleanup.Stop()
		for {
			ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second)
			s.reconcile(ctx)
			cancel()
			select {
			case <-r.ctx.Done():
				r.apply.Lock()
				r.reset()
				r.apply.Unlock()
				return
			case <-cleanup.C:
				ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second)
				_, _ = s.db.ExecContext(ctx, "DELETE FROM ssh_gateway_sessions WHERE lease_until <= clock_timestamp()")
				cancel()
			case <-refresh.C:
			}
		}
	})
}

func (s *Service) Close() {
	if r := s.runtime; r != nil {
		r.stop()
		r.workers.Wait()
	}
}

func (r *runtime) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closeListener != nil {
		r.closeListener()
		r.closeListener = nil
	}
	r.version, r.state, r.failure = "", "disabled", ""
}

func (s *Service) reconcile(ctx context.Context) {
	r := s.runtime
	r.apply.Lock()
	defer r.apply.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	v, err := readSettings(ctx, s.db)
	r.mu.Lock()
	unchanged := err == nil && r.version == v.Version && r.state != "error"
	r.mu.Unlock()
	if unchanged {
		return
	}
	r.reset()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.version = v.Version
	if err != nil {
		r.state, r.failure = "error", "unavailable"
		return
	}
	if !v.Enabled {
		return
	}
	if !v.valid() || r.term == nil || r.hub == nil {
		r.state, r.failure = "error", "unavailable"
		return
	}
	signer, err := s.hostKey(v)
	if err != nil {
		r.state, r.failure = "error", "key_unavailable"
		return
	}
	network := "tcp4"
	if net.ParseIP(v.ListenIP).To4() == nil {
		network = "tcp6"
	}
	addr := net.JoinHostPort(v.ListenIP, strconv.Itoa(v.ListenPort))
	l, err := (&net.ListenConfig{}).Listen(ctx, network, addr)
	if err != nil {
		r.state, r.failure = "error", "bind_failed"
		return
	}
	run, stop := context.WithCancel(r.ctx)
	r.closeListener = func() { stop(); _ = l.Close() }
	r.state = "listening"
	r.workers.Go(func() {
		s.accept(run, l, v.Config, signer)
		// Reject stale callbacks after a configuration change.
		r.mu.Lock()
		defer r.mu.Unlock()
		if run.Err() == nil {
			r.state, r.failure = "error", "unavailable"
			r.closeListener()
			r.closeListener = nil
		}
	})
}

func (s *Service) accept(ctx context.Context, l net.Listener, cfg Config, signer ssh.Signer) {
	r := s.runtime
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		select {
		case r.slots <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		select {
		case r.pending <- struct{}{}:
		default:
			<-r.slots
			_ = conn.Close()
			continue
		}
		r.workers.Go(func() {
			defer func() { <-r.slots }()
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			ip, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
			handshake, cancel := context.WithTimeout(ctx, time.Minute)
			_ = conn.SetDeadline(time.Now().Add(time.Minute))
			var verified identity
			var server *ssh.ServerConn
			var channels <-chan ssh.NewChannel
			var requests <-chan *ssh.Request
			err := s.auth.RateLimit(handshake, "ssh-remote:"+ip, 600)
			if err == nil {
				server, channels, requests, err = ssh.NewServerConn(conn, s.handshake(handshake, cfg, signer, ip, &verified))
			}
			cancel()
			<-r.pending
			if err != nil || verified.ID <= 0 {
				if ctx.Err() == nil {
					s.failedLogin(ctx, ip)
				}
				return
			}
			_ = conn.SetDeadline(time.Time{})
			defer server.Close()
			p := s.newPeer(ctx, server, cfg, ip, verified)
			p.serve(channels, requests)
		})
	}
}
