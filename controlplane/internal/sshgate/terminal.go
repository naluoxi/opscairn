package sshgate

import (
	"bufio"
	"context"
	"errors"
	"io"

	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"golang.org/x/crypto/ssh"
)

type size struct{ Cols, Rows, Width, Height uint32 }

func (w size) valid() bool { return w.Cols > 0 && w.Rows > 0 && w.Cols <= 1000 && w.Rows <= 1000 }

func ptySize(data []byte) (size, string, bool) {
	var r struct {
		Term                      string
		Cols, Rows, Width, Height uint32
		Modes                     string
	}
	if ssh.Unmarshal(data, &r) != nil || len(r.Term) > 256 || len(r.Modes) > 4096 {
		return size{}, "", false
	}
	w := size{Cols: r.Cols, Rows: r.Rows}
	// OpenSSH -tt without a controlling terminal sends a zero window.
	if w.Cols == 0 {
		w.Cols = 80
	}
	if w.Rows == 0 {
		w.Rows = 24
	}
	return w, r.Term, w.valid()
}

func (p *peer) session(next ssh.NewChannel) {
	ch, requests, err := next.Accept()
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	defer ch.Close()
	defer cancel()
	var window size
	var termName string
	env := map[string]string{}
	var done chan uint32
	changes := make(chan size, 1)
	for {
		select {
		case <-ctx.Done():
			return
		case code := <-done:
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
			return
		case req, ok := <-requests:
			if !ok {
				return
			}
			allow := false
			switch req.Type {
			case "env":
				// Accept only locale variables for gateway UI rendering. Never forward upstream.
				if done == nil && len(req.Payload) <= 512 {
					var kv struct{ Name, Value string }
					if ssh.Unmarshal(req.Payload, &kv) == nil && len(kv.Name) <= 32 && len(kv.Value) <= 128 && isAllowedTermEnv(kv.Name) {
						env[kv.Name] = kv.Value
						allow = true
					}
				}
			case "pty-req":
				if done == nil && !window.valid() {
					window, termName, allow = ptySize(req.Payload)
				}
			case "window-change":
				var w size
				if window.valid() && ssh.Unmarshal(req.Payload, &w) == nil && w.valid() {
					window, allow = w, true
					if done != nil {
						select {
						case <-changes:
						default:
						}
						changes <- w
					}
				}
			case "shell":
				if done == nil && window.valid() && len(req.Payload) == 0 {
					allow = true
					done = make(chan uint32, 1)
					break
				}
				fallthrough // A shell without a PTY consumes the client's stdin.
			case "exec", "subsystem":
				t := p.target.Load()
				if done == nil && !window.valid() && t != nil {
					if r, valid := sessionRequest(req.Type, req.Payload); valid {
						p.runSession(ctx, ch, requests, req, t, r)
						return
					}
				}
				p.record("ssh_gateway.deny", "denied", "invalid_session_request")
			case "auth-agent-req@openssh.com", "x11-req":
				p.record("ssh_gateway.deny", "denied", "unsupported_session_request")
			}
			if req.WantReply {
				if err := req.Reply(allow, nil); err != nil {
					return
				}
			}
			if req.Type == "shell" && allow {
				initial := window
				term := termName
				p.workers.Go(func() { done <- p.shell(ctx, ch, initial, term, env, changes) })
			}
		}
	}
}

func (p *peer) shell(ctx context.Context, ch ssh.Channel, window size, termName string, env map[string]string, changes <-chan size) uint32 {
	locale := resolveLocale(env, p.User.Locale)
	msg := messagesFor(locale)
	caps := detectTermCaps(termName, env)
	reader := bufio.NewReader(ch)
	fromMenu := p.target.Load() == nil

	if fromMenu {
		if !p.selecting.CompareAndSwap(false, true) {
			return 1
		}
		defer p.selecting.Store(false)
		if p.target.Load() == nil {
			if err := p.selectRoute(ctx, reader, ch, &window, changes, caps, &msg); err != nil {
				if errors.Is(err, errUserQuit) {
					return 0
				}
				return 1
			}
		}
	} else if !p.HasTOTP {
		// A protocol banner or login callback would also write to batch clients.
		// Only an interactive shell should see this before connecting to the host.
		warnCols := int(window.Cols)
		if warnCols < 40 {
			warnCols = 80
		}
		if _, err := io.WriteString(ch, formatTOTPWarning(caps, msg, warnCols)); err != nil {
			return 1
		}
	}

	t := p.target.Load()
	if t == nil {
		return 1
	}
	if _, err := io.WriteString(ch, formatConnectedLine(*t, caps, msg)); err != nil {
		return 1
	}
	target := gateterm.Target{HostID: t.HostID, ConnectionID: t.ConnectionID, Binding: t.Binding}
	term, err := p.s.runtime.term.Open(ctx, &p.User, target, int(window.Cols), int(window.Rows), p.checkIdentity)
	if err != nil {
		_, _ = io.WriteString(ch.Stderr(), msg.ErrOpenTerminal+"\r\n")
		p.record("ssh_gateway.deny", "denied", "terminal_unavailable")
		return 1
	}
	defer term.Close()
	p.touch()
	p.workers.Go(func() {
		if _, err := io.Copy(activityWriter{term, p}, reader); err != nil {
			_ = term.Close()
		}
	})
	p.workers.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case w := <-changes:
				if err := term.Resize(int(w.Cols), int(w.Rows)); err != nil {
					_ = term.Close()
					return
				}
			}
		}
	})
	_, err = io.Copy(activityWriter{ch, p}, term)
	if err == nil {
		return 0
	}
	var status interface{ ExitStatus() int }
	if errors.As(err, &status) && status.ExitStatus() >= 0 {
		return uint32(status.ExitStatus())
	}
	return 1
}

type activityWriter struct {
	w io.Writer
	p *peer
}

func (w activityWriter) Write(data []byte) (int, error) {
	n, err := w.w.Write(data)
	if n > 0 {
		w.p.touch()
	}
	return n, err
}
