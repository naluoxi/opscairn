package sshgate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"golang.org/x/crypto/ssh"
)

// RFC 4254 section 7.2. The origin fields are client assertions and must
// never be used to authorize a dial or identify the connecting user.
type directRequest struct {
	Host       string
	Port       uint32
	Origin     string
	OriginPort uint32
}

func (p *peer) direct(ch ssh.NewChannel) {
	t := p.target.Load()
	if t == nil {
		_ = ch.Reject(ssh.Prohibited, "Specify the host and connection numbers in the login")
		p.record("ssh_gateway.deny", "denied", "direct_tcpip_unbound")
		return
	}
	var req directRequest
	if len(ch.ExtraData()) > 1024 || ssh.Unmarshal(ch.ExtraData(), &req) != nil || req.Port > 65535 {
		_ = ch.Reject(ssh.Prohibited, "Invalid TCP destination")
		p.record("ssh_gateway.deny", "denied", "direct_tcpip_invalid")
		return
	}
	address, err := gateterm.Destination(req.Host, int(req.Port))
	if err != nil {
		_ = ch.Reject(ssh.Prohibited, "Use localhost or a unicast IP and a fixed port")
		p.record("ssh_gateway.deny", "denied", "direct_tcpip_invalid")
		return
	}
	target := gateterm.Target{HostID: t.HostID, ConnectionID: t.ConnectionID, Binding: t.Binding}
	f, err := p.s.runtime.term.Forward(&p.User, target, func(ctx context.Context, _ string, _ int) error { return p.checkIdentity(ctx) })
	if err != nil {
		_ = ch.Reject(ssh.Prohibited, "Connection is unavailable")
		p.record("ssh_gateway.deny", "denied", "direct_tcpip_unavailable")
		return
	}
	id := uuid.NewString()
	audit := channelAudit{"ssh_gateway.forward", id, fmt.Sprintf("stream=%s destination=%s", id, net.JoinHostPort(address, strconv.Itoa(int(req.Port))))}
	if err = p.auditOpen(audit); err != nil {
		_ = ch.Reject(ssh.Prohibited, "Audit unavailable")
		return
	}
	conn, err := f.DialContext(audit.withOperation(p.ctx), address, int(req.Port))
	if err != nil {
		if errors.Is(err, gateterm.ErrAgentHalfClose) {
			_ = ch.Reject(ssh.Prohibited, "This Agent must be online and support TCP half-close")
		} else {
			_ = ch.Reject(ssh.ConnectionFailed, "Selected host could not open this TCP connection")
		}
		p.auditClose(audit, "failed", "reason=dial_failed")
		return
	}
	defer conn.Close()
	channel, requests, err := ch.Accept()
	if err != nil {
		p.auditClose(audit, "failed", "reason=client_closed")
		return
	}
	p.relay(p.ctx, channel, requests, conn, audit)
}

// Each multiplexed stream and listener has an independent lifetime, even
// when opened on the same authenticated SSH session.
type channelAudit struct {
	action string
	id     string
	note   string
}

func (a channelAudit) operationID() string { return a.action + ":" + a.id }

func (a channelAudit) withOperation(ctx context.Context) context.Context {
	return auth.WithAuditOperation(ctx, a.operationID())
}

func (p *peer) auditOpen(a channelAudit) error {
	ctx, cancel := context.WithTimeout(p.ctx, 3*time.Second)
	defer cancel()
	detail := p.detail(p.target.Load(), "requested", a.note)
	detail.OperationID = a.operationID()
	return p.s.auth.AuditEvent(ctx, p.Username, a.action+".open", p.id, detail)
}

func (p *peer) auditClose(a channelAudit, outcome, result string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), 3*time.Second)
	defer cancel()
	detail := p.detail(p.target.Load(), outcome, a.note+" "+result)
	detail.OperationID = a.operationID()
	_ = p.s.auth.AuditEvent(ctx, p.Username, a.action+".close", p.id, detail)
}

type pumpResult struct {
	toClient bool
	n        int64
	err      error
}

func (p *peer) pump(results chan<- pumpResult, toClient bool, dst io.Writer, src io.Reader) {
	n, err := io.Copy(activityWriter{dst, p}, src)
	if err == nil {
		if half, ok := dst.(interface{ CloseWrite() error }); ok {
			err = half.CloseWrite()
		}
	}
	results <- pumpResult{toClient, n, err}
}

func (p *peer) relay(ctx context.Context, ch ssh.Channel, requests <-chan *ssh.Request, conn net.Conn, audit channelAudit) {
	start := time.Now()
	sent, received, reason, outcome := p.copyStream(ctx, ch, requests, conn)
	p.auditClose(audit, outcome, fmt.Sprintf("bytes_to_client=%d bytes_from_client=%d duration_ms=%d reason=%s",
		sent, received, time.Since(start).Milliseconds(), reason))
}

// A channel EOF closes only that direction. CHANNEL_CLOSE can arrive while
// x/crypto/ssh still holds unread data. Drain those bytes and the final
// CloseWrite before tearing down the remote socket, with a bounded wait
// in case the destination stopped reading.
func (p *peer) copyStream(ctx context.Context, ch ssh.Channel, requests <-chan *ssh.Request, conn net.Conn) (sent, received int64, reason, outcome string) {
	p.touch()
	results := make(chan pumpResult, 2)
	go p.pump(results, false, conn, ch)
	go p.pump(results, true, ch, conn)
	var abort, drain <-chan time.Time
	var stopped, inputDone bool
	reason, outcome = "eof", "succeeded"
	stop := func(why string) {
		if stopped {
			return
		}
		stopped = true
		drain = nil
		reason = why
		_ = conn.Close()
		_ = ch.Close()
		// An SSH peer that ignores CLOSE can otherwise keep a blocked Read
		// and its channel slot indefinitely on a busy multiplexed transport.
		abort = time.After(3 * time.Second)
	}
	done := ctx.Done()
	for left := 2; left > 0; {
		select {
		case r := <-results:
			left--
			if r.toClient {
				sent = r.n
			} else {
				received = r.n
				inputDone = true
			}
			if r.err != nil && !stopped {
				outcome = "failed"
				if r.toClient && errors.Is(r.err, io.EOF) && !inputDone {
					drain = time.After(10 * time.Second)
				} else {
					stop("stream_error")
				}
			}
			if inputDone && drain != nil {
				stop("channel_closed")
			}
		case <-done:
			done = nil
			stop("cancelled")
		case req, ok := <-requests:
			if !ok {
				requests = nil
				if inputDone {
					stop("channel_closed")
				} else if !stopped && drain == nil {
					drain = time.After(10 * time.Second)
				}
			} else if req.WantReply {
				_ = req.Reply(false, nil)
			}
		case <-drain:
			outcome = "failed"
			stop("drain_timeout")
		case <-abort:
			abort = nil
			p.close("channel_timeout")
		}
	}
	_ = ch.Close()
	_ = conn.Close()
	return sent, received, reason, outcome
}
