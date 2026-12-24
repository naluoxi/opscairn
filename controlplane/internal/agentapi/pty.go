package agentapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

// PTY exposes an interactive byte stream over a single Agent generation. The
// caller supplies a fresh, audited session ID and owns Close on every exit.
type PTY struct {
	hub       *Hub
	owner     *agentConn
	bridge    *terminalBridge
	ctx       context.Context
	closeOnce sync.Once
	readMu    sync.Mutex
	pending   []byte
}

func terminalSize(cols, rows int) (int32, int32, error) {
	if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		return 0, 0, errors.New("invalid terminal size")
	}
	return int32(cols), int32(rows), nil
}

func (h *Hub) OpenPTY(ctx context.Context, agentID, sessionID string, cols, rows int) (*PTY, error) {
	if agentID == "" || sessionID == "" {
		return nil, errors.New("invalid terminal request")
	}
	width, height, err := terminalSize(cols, rows)
	if err != nil {
		return nil, err
	}
	opening, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	b := NewTerminalBridge(sessionID, agentID)
	b.strictOutput = true
	p := &PTY{ctx: ctx, hub: h, bridge: b}
	err = h.withActiveAgent(opening, agentID, func(c *agentConn) error {
		h.mu.Lock()
		if h.conns[agentID] != c || h.bridges[sessionID] != nil {
			h.mu.Unlock()
			return errors.New("terminal registration failed")
		}
		p.owner = c
		h.bridges[sessionID] = b
		h.mu.Unlock()
		// Use the default shell and never request a personal-space mount.
		return c.openPTY(opening, sessionID, "", width, height, false)
	})
	if err != nil {
		if p.owner != nil {
			p.Close()
		}
		return nil, err
	}
	return p, nil
}

type ptyExit int

func (ptyExit) Error() string     { return "remote PTY exited with a nonzero status" }
func (e ptyExit) ExitStatus() int { return int(e) }

func (p *PTY) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	p.readMu.Lock()
	defer p.readMu.Unlock()
	for len(p.pending) == 0 {
		select {
		case <-p.ctx.Done():
			return 0, p.ctx.Err()
		case p.pending = <-p.bridge.output:
		case <-p.bridge.closed:
			// The exit notification may arrive while earlier output is still queued.
			select {
			case p.pending = <-p.bridge.output:
				continue
			default:
			}
			code := p.bridge.exitCode
			if code < 0 {
				return 0, io.ErrUnexpectedEOF
			}
			if code != 0 {
				return 0, ptyExit(code)
			}
			return 0, io.EOF
		}
	}
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	n := copy(dst, p.pending)
	p.pending = p.pending[n:]
	return n, nil
}

func (p *PTY) send(msg *agentv1.ControlMessage) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	select {
	case <-p.bridge.closed:
		return io.ErrClosedPipe
	default:
	}
	ctx, cancel := context.WithTimeout(p.ctx, 3*time.Second)
	defer cancel()
	return p.owner.sendCtrlContext(ctx, msg)
}

func (p *PTY) Write(src []byte) (int, error) {
	sent := 0
	for len(src) > 0 {
		n := min(len(src), 32<<10)
		// The Agent's send queue may retain this chunk after Write returns.
		if err := p.send(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_TerminalInput{TerminalInput: &agentv1.TerminalInput{
			SessionId: p.bridge.sessionID, Data: bytes.Clone(src[:n]),
		}}}); err != nil {
			return sent, err
		}
		sent += n
		src = src[n:]
	}
	return sent, nil
}

func (p *PTY) Resize(cols, rows int) error {
	width, height, err := terminalSize(cols, rows)
	if err != nil {
		return err
	}
	return p.send(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_TerminalResize{TerminalResize: &agentv1.TerminalResize{
		SessionId: p.bridge.sessionID, Cols: width, Rows: height,
	}}})
}

func (p *PTY) Close() error {
	p.closeOnce.Do(func() {
		h, b := p.hub, p.bridge
		h.mu.Lock()
		registered := h.bridges[b.sessionID] == b
		if registered {
			delete(h.bridges, b.sessionID)
		}
		h.mu.Unlock()
		b.Close()
		if registered {
			_ = p.owner.sendCtrl(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_TerminalClose{TerminalClose: &agentv1.TerminalClose{
				SessionId: b.sessionID, Reason: "SSH client disconnected",
			}}})
		}
	})
	return nil
}
