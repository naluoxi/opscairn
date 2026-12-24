package gateterm

import (
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

type testReverseListener struct {
	net.Listener
	conn   net.Conn
	closed bool
}

func (l *testReverseListener) Accept() (net.Conn, error) { return l.conn, nil }
func (l *testReverseListener) Close() error              { l.closed = true; return nil }

type outsidePeer struct{ net.Conn }

func (outsidePeer) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 5), Port: 10001}
}

func TestReverseLoopbackRejectsUnexpectedOrigin(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	raw := &testReverseListener{conn: outsidePeer{a}}
	released := 0
	l := &reverseListener{
		Listener: raw, loopback: true,
		release: sync.OnceFunc(func() { released++ }),
		verify:  func() error { return nil },
	}
	if _, err := l.Accept(); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("non-loopback source reached a loopback listener", err)
	}
	l.Close()
	if !raw.closed || released != 1 {
		t.Fatal("unsafe binding survived an unexpected external peer")
	}
}
