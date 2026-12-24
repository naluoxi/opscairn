package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

// Exercise the production Agent, mutual TLS, enrollment and Connect pumps.
// Both ends of this fixture must share the same loopback namespace.
func TestReverseListenerRealAgent(t *testing.T) {
	if os.Getenv("OPSCAIRN_TEST_AGENT_HOST") != "" {
		t.Skip("loopback fixture requires a local Agent")
	}
	f := newTerminalFixture(t, true)
	waitTerminal(t, func() bool { return f.hub.SupportsReverseTunnel(f.agentID) })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	addr := occupied.Addr().(*net.TCPAddr)
	listen := func() (net.Listener, error) {
		return f.hub.ListenTCP(ctx, f.agentID, addr.IP.String(), addr.Port)
	}
	if ln, err := listen(); err == nil {
		ln.Close()
		t.Fatal("occupied port reported as bound")
	}
	occupied.Close()
	for _, end := range []string{"cancel", "transport"} {
		ln, err := listen()
		if err != nil {
			t.Fatal(err)
		}
		open := func() (*net.TCPConn, net.Conn) {
			socket, err := net.DialTimeout("tcp4", addr.String(), 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { socket.Close() })
			conn, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			if conn.RemoteAddr().String() != socket.LocalAddr().String() {
				t.Fatal("originator changed in transit")
			}
			return socket.(*net.TCPConn), conn
		}
		idle, pending := open()
		active, data := open()
		// An idle socket must not block a second flow or renewal.
		active.SetDeadline(time.Now().Add(4 * time.Second))
		data.SetDeadline(time.Now().Add(4 * time.Second))
		if _, err := data.Write([]byte("request")); err != nil {
			t.Fatal(err)
		}
		if err := data.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(active); err != nil || string(b) != "request" {
			t.Fatalf("request %q, %v", b, err)
		}
		reply := bytes.Repeat([]byte("reply"), 12000)
		if _, err := active.Write(reply); err != nil {
			t.Fatal(err)
		}
		active.CloseWrite()
		if got, err := io.ReadAll(data); err != nil || !bytes.Equal(got, reply) {
			t.Fatalf("reply %d/%d, %v", len(got), len(reply), err)
		}
		data.Close()
		active.Close()

		if end == "cancel" {
			if err := ln.Close(); err != nil {
				t.Fatal(err)
			}
		} else {
			f.dropTransport()
		}
		if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
			t.Fatalf("listener survived %s", end)
		}
		for _, conn := range []net.Conn{idle, pending} {
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("flow survived %s", end)
			}
		}
		waitTerminal(t, func() bool {
			check, err := net.Listen("tcp4", addr.String())
			if err != nil {
				return false
			}
			check.Close()
			return true
		})
	}
}
