package sshgate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"golang.org/x/crypto/ssh"
)

type size struct{ Cols, Rows, Width, Height uint32 }

func (w size) valid() bool { return w.Cols > 0 && w.Rows > 0 && w.Cols <= 1000 && w.Rows <= 1000 }

func ptySize(data []byte) (size, bool) {
	var r struct {
		Term                      string
		Cols, Rows, Width, Height uint32
		Modes                     string
	}
	if ssh.Unmarshal(data, &r) != nil || len(r.Term) > 256 || len(r.Modes) > 4096 {
		return size{}, false
	}
	w := size{Cols: r.Cols, Rows: r.Rows}
	// OpenSSH -tt without a controlling terminal sends a zero window.
	if w.Cols == 0 {
		w.Cols = 80
	}
	if w.Rows == 0 {
		w.Rows = 24
	}
	return w, w.valid()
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
			case "pty-req":
				if done == nil && !window.valid() {
					window, allow = ptySize(req.Payload)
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
				p.workers.Go(func() { done <- p.shell(ctx, ch, initial, changes) })
			}
		}
	}
}

func (p *peer) shell(ctx context.Context, ch ssh.Channel, window size, changes <-chan size) uint32 {
	// A protocol banner or a login callback would also write to batch clients.
	// Only an interactive shell should see this before connecting to the host.
	if !p.HasTOTP {
		if _, err := io.WriteString(ch, "WARNING: TOTP is disabled for this OpsCairn account.\r\n"+
			"Exposing this SSH server to the public internet without TOTP is dangerous.\r\n"+
			"Enable TOTP in Account Security.\r\n"); err != nil {
			return 1
		}
	}
	reader := bufio.NewReader(ch)
	if p.target.Load() == nil {
		if !p.selecting.CompareAndSwap(false, true) {
			return 1
		}
		defer p.selecting.Store(false)
		if p.target.Load() == nil && p.selectRoute(ctx, reader, ch) != nil {
			return 1
		}
	}
	t := p.target.Load()
	if t == nil {
		return 1
	}
	target := gateterm.Target{HostID: t.HostID, ConnectionID: t.ConnectionID, Binding: t.Binding}
	term, err := p.s.runtime.term.Open(ctx, &p.User, target, int(window.Cols), int(window.Rows), p.checkIdentity)
	if err != nil {
		_, _ = io.WriteString(ch.Stderr(), "Cannot open the selected terminal. Check access and connection status.\r\n")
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

// Asset and connection names are untrusted terminal output. Strip control
// characters and bidi formatting before displaying them in the selector.
func label(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}

func menuLine(r *bufio.Reader, w io.Writer) (string, error) {
	var line []rune
	for len(line) < 128 {
		ch, _, err := r.ReadRune()
		if err != nil {
			return "", err
		}
		switch ch {
		case '\r', '\n':
			_, _ = io.WriteString(w, "\r\n")
			return strings.TrimSpace(string(line)), nil
		case 3, 4:
			return "", io.EOF
		case '\b', 127:
			if len(line) > 0 {
				line = line[:len(line)-1]
				_, _ = io.WriteString(w, "\b \b")
			}
		default:
			if unicode.IsPrint(ch) {
				line = append(line, ch)
				if _, err = io.WriteString(w, string(ch)); err != nil {
					return "", err
				}
			}
		}
	}
	return "", errLogin
}

func (p *peer) selectRoute(ctx context.Context, r *bufio.Reader, w io.Writer) error {
	fetch, cancel := context.WithTimeout(ctx, 4*time.Second)
	choices, err := p.choices(fetch)
	cancel()
	if err != nil {
		return err
	}
	rows := make([]string, len(choices))
	for i, t := range choices {
		desc := "Agent"
		if t.ConnectionID != 0 {
			desc = fmt.Sprintf("SSH %s (%s)", label(t.ConnectionName), label(t.RemoteUser))
		}
		rows[i] = fmt.Sprintf("%s+%s  %s  %s  [%s]", t.HostNumber, t.ConnectionNumber, label(t.HostName), desc, t.Availability)
	}
	filter := ""
	for {
		_, _ = io.WriteString(w, "\r\nOpsCairn\r\n")
		for _, row := range rows {
			if strings.Contains(strings.ToLower(row), filter) {
				if _, err = io.WriteString(w, row+"\r\n"); err != nil {
					return err
				}
			}
		}
		_, _ = io.WriteString(w, "Host+connection, /search, or q: ")
		input, err := menuLine(r, w)
		if err != nil || input == "q" {
			return io.EOF
		}
		p.touch()
		if strings.HasPrefix(input, "/") {
			filter = strings.ToLower(strings.TrimPrefix(input, "/"))
			continue
		}
		wanted, err := ParseLogin(p.Username + "+" + input)
		if err == nil {
			var found *Target
			for i, t := range choices {
				if wanted.Host == t.Host && (wanted.Connection == 0 || wanted.Connection == t.Number) {
					if found != nil {
						found = nil
						break
					}
					found = &choices[i]
				}
			}
			if found != nil {
				bind, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				if err := p.bind(bind, *found); err != nil {
					_, _ = io.WriteString(w, "Access changed. Reconnect to refresh.\r\n")
					p.record("ssh_gateway.deny", "denied", "selection")
					return err
				}
				return nil
			}
		}
		_, _ = io.WriteString(w, "Select one listed connection.\r\n")
	}
}
