package jdbcworker

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestBridgeAdmissionIsolationAndLifetime(t *testing.T) {
	var dials atomic.Int32
	open := func() (*socketBridge, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		bridge, err := newSocketBridge(ctx, func(context.Context) (net.Conn, error) {
			dials.Add(1)
			local, remote := net.Pipe()
			go func() { defer remote.Close(); _, _ = io.Copy(remote, remote) }()
			return local, nil
		}, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		t.Cleanup(cancel)
		return bridge, cancel
	}
	first, cancel := open()
	second, _ := open()
	connect := func(bridge, tokenOwner *socketBridge, valid bool) net.Conn {
		t.Helper()
		conn, err := net.DialTimeout("tcp", bridge.listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		hello := append([]byte("OCJB"), tokenOwner.token[:]...)
		if _, err := conn.Write(hello); err != nil {
			t.Fatal(err)
		}
		var ack [1]byte
		_, err = io.ReadFull(conn, ack[:])
		if valid && (err != nil || ack[0] != 1) || !valid && err == nil {
			t.Fatalf("bridge admission valid=%v err=%v", valid, err)
		}
		return conn
	}
	connect(first, second, false)
	if dials.Load() != 0 {
		t.Fatal("a foreign session token reached the target dialer")
	}
	one := connect(first, first, true)
	two := connect(second, second, true)
	echo := func(conn net.Conn) {
		t.Helper()
		payload := []byte("independent session")
		if _, err := conn.Write(payload); err != nil {
			t.Fatal(err)
		}
		actual := make([]byte, len(payload))
		if _, err := io.ReadFull(conn, actual); err != nil || !bytes.Equal(actual, payload) {
			t.Fatalf("byte forwarding failed: %v", err)
		}
	}
	echo(one)
	echo(two)
	cancel()
	if _, err := one.Read(make([]byte, 1)); err == nil {
		t.Fatal("expired lifetime retained an active stream")
	}
	echo(two)
	if dials.Load() != 2 {
		t.Fatalf("unexpected target dials: %d", dials.Load())
	}
}
