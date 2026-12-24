package agentapi

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naluoxi/opscairn/proto/sshexec"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

var ErrSSHExecUnsupported = errors.New("Agent 不支持 SSH 非交互命令，请升级 Agent")

func (h *Hub) SupportsSSHExec(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	agent := h.conns[agentID]
	return agent != nil && agent.sshExecCapable
}

// SSHExec represents one admitted non-interactive SSH command. The caller must
// authorize the exact terminal target before Start and keep its lease alive
// for the whole command. Run CopyOutput concurrently with stdin forwarding.
type SSHExec struct {
	ctx       context.Context
	conn      *tcpstream.Conn
	attempted atomic.Bool
	started   atomic.Bool
	copying   atomic.Bool

	input   sync.Mutex
	eof     bool
	pending chan struct{}
}

// OpenSSHExec binds the authenticated Agent generation without sending the
// command. Client-side admission and audit can still fail without side effects.
func (h *Hub) OpenSSHExec(ctx context.Context, agentID string) (*SSHExec, error) {
	conn, err := h.openTunnel(ctx, agentID, "", 0, dataStreamOptions{sshExec: true})
	if err != nil {
		return nil, err
	}
	return &SSHExec{ctx: ctx, conn: conn, pending: make(chan struct{}, sshexec.InputWindow)}, nil
}

// Start is single-use, including on timeout. An interrupted acknowledgement
// has an unknown outcome and must never cause automatic resubmission.
func (x *SSHExec) Start(command string) error {
	return x.start(sshexec.Start, command)
}

// StartShell runs a non-PTY shell reading commands from standard input.
func (x *SSHExec) StartShell() error {
	return x.start(sshexec.StartShell, "")
}

func (x *SSHExec) start(mode sshexec.Kind, command string) (err error) {
	if !x.attempted.CompareAndSwap(false, true) {
		return sshexec.ErrProtocol
	}
	defer func() {
		if err != nil {
			x.Close()
		}
	}()
	if mode == sshexec.Start && !sshexec.ValidCommand(command) {
		return sshexec.ErrProtocol
	}
	if err := x.ctx.Err(); err != nil {
		return err
	}
	if err := x.conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	if err := sshexec.Write(x.conn, mode, []byte(command)); err != nil {
		return err
	}
	kind, _, err := sshexec.Read(x.conn)
	if err != nil {
		return err
	}
	if kind != sshexec.Started {
		return sshexec.ErrProtocol
	}
	if err := x.conn.SetDeadline(time.Time{}); err != nil {
		return err
	}
	if err := x.ctx.Err(); err != nil {
		return err
	}
	x.started.Store(true)
	return nil
}

func (x *SSHExec) Write(data []byte) (int, error) {
	x.input.Lock()
	defer x.input.Unlock()
	if !x.started.Load() || x.eof {
		return 0, io.ErrClosedPipe
	}
	n := 0
	for len(data) != 0 {
		select {
		case x.pending <- struct{}{}:
		case <-x.conn.Done():
			return n, net.ErrClosed
		}
		size := min(sshexec.ChunkSize, len(data))
		if err := sshexec.Write(x.conn, sshexec.Stdin, data[:size]); err != nil {
			x.Close()
			return n, err
		}
		n += size
		data = data[size:]
	}
	return n, nil
}

// CloseWrite delivers EOF to the process without abandoning its output.
func (x *SSHExec) CloseWrite() error {
	x.input.Lock()
	defer x.input.Unlock()
	if !x.started.Load() {
		return io.ErrClosedPipe
	}
	if x.eof {
		return nil
	}
	x.eof = true
	if err := sshexec.Write(x.conn, sshexec.InputEOF, nil); err != nil {
		x.Close()
		return err
	}
	return nil
}

func (x *SSHExec) CopyOutput(stdout, stderr io.Writer) (uint32, error) {
	if !x.started.Load() || !x.copying.CompareAndSwap(false, true) {
		return 0, sshexec.ErrProtocol
	}
	defer x.Close()
	for {
		kind, data, err := sshexec.Read(x.conn)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		switch kind {
		case sshexec.Consumed:
			select {
			case <-x.pending:
			default:
				return 0, sshexec.ErrProtocol
			}
		case sshexec.Stdout, sshexec.Stderr:
			w := stdout
			if kind == sshexec.Stderr {
				w = stderr
			}
			n, err := w.Write(data)
			if err != nil {
				return 0, err
			}
			if n != len(data) {
				return 0, io.ErrShortWrite
			}
		case sshexec.Exit:
			return binary.BigEndian.Uint32(data), nil
		default:
			return 0, sshexec.ErrProtocol
		}
	}
}

// Close deliberately needs no input lock. It must interrupt an in-flight
// Start, a reader waiting for output, or a writer waiting for input credit.
func (x *SSHExec) Close() error { return x.conn.Close() }
