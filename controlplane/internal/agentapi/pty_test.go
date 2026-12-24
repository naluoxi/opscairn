package agentapi

import (
	"bytes"
	"errors"
	"io"
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func testPTY(t *testing.T) (*Hub, *agentConn, *PTY) {
	t.Helper()
	h := NewHub()
	c := &agentConn{
		agentID: "agent", outCh: make(chan *agentv1.ControlMessage, 10),
		stop: make(chan struct{}), personalMountNamespace: true,
	}
	h.RegisterConn(c)
	p, err := h.OpenPTY(t.Context(), "agent", "session", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	req := (<-c.outCh).GetTerminalOpen()
	if req.GetSessionId() != "session" || req.GetCols() != 80 || req.GetRows() != 24 ||
		req.GetShell() != "" || req.GetPrivateMountNamespace() {
		t.Fatal("unexpected PTY request")
	}
	return h, c, p
}

func TestPTYSingleOwnerAndExitStatus(t *testing.T) {
	h, c, p := testPTY(t)
	if _, err := h.OpenPTY(t.Context(), c.agentID, "session", 80, 24); err == nil {
		t.Fatal("duplicate session replaced an existing PTY")
	}
	for _, foreign := range []*agentConn{{agentID: "agent"}, {agentID: "other"}} {
		h.deliverOutput(foreign, "session", []byte("wrong"))
		h.deliverClosed(foreign, "session", 0)
	}
	input := []byte("input")
	if n, err := p.Write(input); n != len(input) || err != nil {
		t.Fatal(n, err)
	}
	clear(input)
	if !bytes.Equal((<-c.outCh).GetTerminalInput().GetData(), []byte("input")) {
		t.Fatal("input buffer retained by send queue")
	}
	if p.Resize(-1, 1) == nil || p.Resize(1, 1001) == nil {
		t.Fatal("invalid dimensions accepted")
	}
	if err := p.Resize(131, 47); err != nil {
		t.Fatal(err)
	}
	size := (<-c.outCh).GetTerminalResize()
	if size.GetCols() != 131 || size.GetRows() != 47 {
		t.Fatal("incorrect resize")
	}
	h.deliverOutput(c, "session", []byte("first"))
	h.deliverOutput(c, "session", []byte("last"))
	h.deliverClosed(c, "session", 7)
	first := make([]byte, 2)
	if _, err := io.ReadFull(p, first); err != nil || string(first) != "fi" {
		t.Fatal("incorrect partial read", err)
	}
	out, err := io.ReadAll(p)
	var exit interface{ ExitStatus() int }
	if string(out) != "rstlast" || !errors.As(err, &exit) || exit.ExitStatus() != 7 {
		t.Fatal("missing trailing output or exit status", err)
	}
	if _, err := p.Write(input); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("write after remote exit succeeded")
	}
	p.Close()
	if len(c.outCh) != 0 {
		t.Fatal("remote exit caused a duplicate close")
	}
}

func TestPTYConnectionGenerationAndOverflow(t *testing.T) {
	t.Run("reconnect", func(t *testing.T) {
		h, c, p := testPTY(t)
		replacement := &agentConn{agentID: c.agentID, outCh: make(chan *agentv1.ControlMessage, 1)}
		h.RegisterConn(replacement)
		if _, err := io.ReadAll(p); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("connection loss treated as successful exit")
		}
		if p.Resize(90, 30) == nil {
			t.Fatal("accepted resize after reconnect")
		}
		p.Close()
		if len(replacement.outCh) != 0 {
			t.Fatal("stale PTY message reached new connection")
		}
	})
	t.Run("overflow", func(t *testing.T) {
		h, c, p := testPTY(t)
		for range cap(p.bridge.output) + 1 {
			h.deliverOutput(c, "session", []byte("x"))
		}
		if _, err := io.ReadAll(p); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("lost output silently")
		}
		p.Close()
		p.Close()
		if len(c.outCh) != 1 || (<-c.outCh).GetTerminalClose().GetSessionId() != "session" {
			t.Fatal("remote PTY was not closed exactly once")
		}
	})
}

func TestPTYSizeBoundsBeforeDispatch(t *testing.T) {
	h, c, p := testPTY(t)
	for _, pair := range [][2]int{{0, 1}, {1, -1}, {1001, 1}, {1, 1001}, {int(^uint(0) >> 1), 24}} {
		cols, rows := pair[0], pair[1]
		if h.OpenTerminal("agent", "web", "", cols, rows, false) == nil ||
			h.SendTerminalResize("agent", "web", cols, rows) == nil || p.Resize(cols, rows) == nil {
			t.Fatalf("invalid dimensions accepted %v", pair)
		}
		if _, err := h.OpenPTY(t.Context(), "agent", "invalid", cols, rows); err == nil {
			t.Fatalf("invalid SSH terminal opened %v", pair)
		}
	}
	if len(c.outCh) != 0 {
		t.Fatal("invalid dimensions reached the Agent")
	}
	if err := h.OpenTerminal("agent", "web", "", 1, 1000, false); err != nil {
		t.Fatal(err)
	}
	if open := (<-c.outCh).GetTerminalOpen(); open.GetCols() != 1 || open.GetRows() != 1000 {
		t.Fatal("valid dimensions changed")
	}
}
