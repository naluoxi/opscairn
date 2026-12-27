package sshgate

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"golang.org/x/crypto/ssh"
)

type peer struct {
	identity
	id, ip    string
	tcpPeer   string
	cfg       Config
	s         *Service
	conn      *ssh.ServerConn
	ctx       context.Context
	cancel    context.CancelCauseFunc
	target    atomic.Pointer[Target]
	selecting atomic.Bool
	last      atomic.Int64
	channels  chan struct{}
	workers   sync.WaitGroup
	recheck   chan struct{}
}

type endReason string

func (r endReason) Error() string { return string(r) }

func (s *Service) newPeer(ctx context.Context, conn *ssh.ServerConn, cfg Config, ip, tcpPeer string, verified identity) *peer {
	ctx, cancel := context.WithCancelCause(ctx)
	p := &peer{identity: verified, id: uuid.NewString(), ip: ip, tcpPeer: tcpPeer,
		cfg: cfg, s: s, conn: conn, ctx: ctx, cancel: cancel, channels: make(chan struct{}, 32)}
	p.recheck = make(chan struct{}, 1)
	p.touch()
	return p
}

func (p *peer) touch()                 { p.last.Store(time.Now().UnixNano()) }
func (p *peer) close(reason endReason) { p.cancel(reason); _ = p.conn.Close() }

func (s *Service) failedLogin(parent context.Context, ip, tcpPeer, code, reason string) {
	ctx, stop := context.WithTimeout(parent, 3*time.Second)
	defer stop()
	detail := "source=" + ip + " tcp_peer=" + tcpPeer
	if reason != "" {
		detail += " failure=" + reason
	}
	_ = s.auth.AuditEvent(ctx, "unknown", "ssh_gateway.login", "ssh", auth.AuditDetail{ActorType: "unknown", Outcome: "denied",
		ResourceType: "gateway", ReasonCode: code, Context: detail})
}

func (p *peer) detail(t *Target, outcome, note string) auth.AuditDetail {
	d := auth.UserAudit(p.ID, outcome, fmt.Sprintf("source=%s tcp_peer=%s method=%s %s", p.ip, p.tcpPeer, p.method, note))
	d.SessionID = p.id
	d.PublicFingerprint = p.fingerprint
	if cert := p.certificate; cert.id != 0 {
		d.CredentialID, d.ExpiresAt = cert.id, &cert.expires
		d.Context += fmt.Sprintf(" grant=%d certificate=%d", cert.grant, cert.id)
	}
	d.ResourceType = "gateway"
	if outcome == "denied" {
		d.ReasonCode = "access_denied"
	}
	if t != nil {
		d.HostID, d.HostName = t.HostID, t.HostName
		d.ConnectionID, d.ConnectionName = t.ConnectionID, t.ConnectionName
		d.AuthenticationUsername = t.RemoteUser
		if t.ConnectionID == 0 {
			d.AgentID = t.Binding
		}
		d.ResourceContext = t.Login
	}
	return d
}

func (p *peer) record(action, outcome, note string) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(p.ctx), 3*time.Second)
	defer stop()
	_ = p.s.auth.AuditEvent(ctx, p.Username, action, p.id, p.detail(p.target.Load(), outcome, note))
}

func (s *Service) availability(t Target) string {
	if t.Binding == "" {
		return "unavailable"
	}
	if t.ConnectionID != 0 {
		return "unknown"
	}
	if s.runtime != nil && s.runtime.hub != nil {
		if _, ok := s.runtime.hub.Conn(t.Binding); ok {
			return "online"
		}
	}
	return "offline"
}

func (p *peer) choices(ctx context.Context) ([]Target, error) {
	items, err := p.s.Targets(ctx, &p.User, 0)
	if err != nil {
		return nil, err
	}
	selected := items[:0]
	for _, t := range items {
		if (p.login.Host == 0 || p.login.Host == t.Host) && (p.login.Connection == 0 || p.login.Connection == t.Number) {
			selected = append(selected, t)
		}
	}
	if len(selected) == 0 {
		return nil, authz.ErrDenied
	}
	return selected, nil
}

func (p *peer) bind(ctx context.Context, t Target) error {
	if p.target.Load() != nil || t.Binding == "" || p.s.availability(t) == "offline" || !p.certificate.matches(t) {
		return authz.ErrDenied
	}
	if err := p.checkIdentity(ctx); err != nil {
		return err
	}
	if err := p.s.CheckTarget(ctx, &p.User, t); err != nil {
		return err
	}
	tx, err := p.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var one int
	err = tx.QueryRowContext(ctx, `UPDATE ssh_gateway_sessions SET host_id=$1,connection_number=$2,binding=$3
 WHERE id=$4 AND host_id IS NULL AND lease_until>clock_timestamp() RETURNING 1`, t.HostID, t.Number, t.Binding, p.id).Scan(&one)
	if err != nil {
		return err
	}
	if err = p.s.auth.AuditEventInTx(ctx, tx, p.Username, "ssh_gateway.bind", p.id, p.detail(&t, "succeeded", "")); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if !p.target.CompareAndSwap(nil, &t) {
		return authz.ErrDenied
	}
	return nil
}

func (p *peer) serve(channels <-chan ssh.NewChannel, requests <-chan *ssh.Request) {
	defer p.cancel(nil)
	// Expiry must interrupt existing terminals, streams and remote listeners
	// even while the regular permission check is waiting on the database.
	if p.certificate.id != 0 {
		expiry := time.AfterFunc(time.Until(p.certificate.expires), func() { p.close("certificate_expired") })
		defer expiry.Stop()
	}
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	choices, err := p.choices(ctx)
	if p.certificate.id != 0 && (len(choices) != 1 || !p.certificate.matches(choices[0])) {
		err = authz.ErrDenied
	}
	if err == nil {
		err = p.admit(ctx)
	}
	if err != nil {
		cancel()
		p.record("ssh_gateway.deny", "denied", "admission")
		return
	}
	p.s.runtime.live.Store(p.id, p)
	defer p.finish()
	if p.login.Host != 0 && len(choices) == 1 {
		err = p.bind(ctx, choices[0])
	}
	if err == nil {
		err = p.check(ctx)
	}
	cancel()
	if err != nil {
		p.record("ssh_gateway.deny", "denied", "selection")
		return
	}
	p.workers.Go(p.watch)
	p.workers.Go(func() { p.globalRequests(requests) })
	for {
		select {
		case <-p.ctx.Done():
			return
		case ch, ok := <-channels:
			if !ok {
				return
			}
			select {
			case p.channels <- struct{}{}:
				p.workers.Go(func() {
					defer func() { <-p.channels }()
					p.channel(ch)
				})
			default:
				_ = ch.Reject(ssh.ResourceShortage, "Too many channels")
			}
		}
	}
}

func (p *peer) finish() {
	p.s.runtime.live.Delete(p.id)
	p.close("client_closed")
	p.workers.Wait()
	reason, ok := context.Cause(p.ctx).(endReason)
	if !ok {
		reason = "server_stopped"
	}
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_, _ = p.s.db.ExecContext(ctx, "DELETE FROM ssh_gateway_sessions WHERE id=$1", p.id)
	p.record("ssh_gateway.close", "succeeded", "reason="+string(reason))
}

func (p *peer) globalRequests(requests <-chan *ssh.Request) {
	active := make(map[netip.AddrPort]*remoteListener)
	for req := range requests {
		// A transport keepalive never counts as interactive activity.
		var ok bool
		switch req.Type {
		case "keepalive@openssh.com":
			ok = true
		case "tcpip-forward", "cancel-tcpip-forward":
			ok = p.remoteRequest(active, req)
		}
		if req.WantReply {
			if err := req.Reply(ok, nil); err != nil {
				p.close("reply_failed")
				return
			}
		}
	}
}

func (p *peer) channel(ch ssh.NewChannel) {
	ctx, stop := context.WithTimeout(p.ctx, 3*time.Second)
	err := p.check(ctx)
	stop()
	if err != nil {
		_ = ch.Reject(ssh.Prohibited, "Access revoked")
		p.close("revoked")
		return
	}
	if ch.ChannelType() == "direct-tcpip" {
		p.direct(ch)
		return
	}
	if ch.ChannelType() == "session" && len(ch.ExtraData()) == 0 {
		p.session(ch)
		return
	}
	_ = ch.Reject(ssh.Prohibited, "Unsupported SSH channel")
	p.record("ssh_gateway.deny", "denied", "unsupported_channel")
}
