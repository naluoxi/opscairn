package jdbcworker

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestSOCKSBridgeRequiresSessionAndOriginalEndpoint(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var dials atomic.Int32
	bridge, err := newSocketBridge(ctx, func(context.Context) (net.Conn, error) {
		dials.Add(1)
		local, remote := net.Pipe()
		go func() { defer remote.Close(); _, _ = io.Copy(remote, remote) }()
		return local, nil
	}, &socksTarget{host: "db.example", port: 2484})
	if err != nil {
		t.Fatal(err)
	}
	connect := func() net.Conn {
		t.Helper()
		conn, err := net.DialTimeout("tcp", bridge.listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		return conn
	}
	unauthenticated := connect()
	_, _ = unauthenticated.Write([]byte{5, 1, 0})
	var refusal [2]byte
	if _, err := io.ReadFull(unauthenticated, refusal[:]); err != nil || refusal != [2]byte{5, 255} {
		t.Fatal("anonymous SOCKS client admitted", err)
	}
	for _, probe := range []struct{ password, host string }{
		{hex.EncodeToString(make([]byte, 32)), "db.example"},
		{hex.EncodeToString(bridge.token[:]), "other.example"},
		{hex.EncodeToString(bridge.token[:]), "db.example"},
	} {
		conn := connect()
		_, _ = conn.Write([]byte{5, 2, 0, 2})
		var ack [2]byte
		if _, err := io.ReadFull(conn, ack[:]); err != nil || ack != [2]byte{5, 2} {
			t.Fatal("SOCKS authentication not required", err)
		}
		auth := append([]byte{1, 8}, []byte("opscairn")...)
		auth = append(auth, 64)
		auth = append(auth, []byte(probe.password)...)
		_, _ = conn.Write(auth)
		if _, err := io.ReadFull(conn, ack[:]); err != nil {
			t.Fatal(err)
		}
		if probe.password != hex.EncodeToString(bridge.token[:]) {
			if ack != [2]byte{1, 1} || dials.Load() != 0 {
				t.Fatal("foreign session token reached a destination")
			}
			continue
		}
		request := append([]byte{5, 1, 0, 3, byte(len(probe.host))}, []byte(probe.host)...)
		request = binary.BigEndian.AppendUint16(request, 2484)
		_, _ = conn.Write(request)
		var ready [10]byte
		_, err := io.ReadFull(conn, ready[:])
		if probe.host != "db.example" {
			if err == nil || dials.Load() != 0 {
				t.Fatal("a requested destination replaced the saved endpoint")
			}
			continue
		}
		if err != nil || ready[1] != 0 || dials.Load() != 1 {
			t.Fatal("authorized SOCKS stream failed", err)
		}
		_, _ = conn.Write([]byte{42})
		var value [1]byte
		if _, err := io.ReadFull(conn, value[:]); err != nil || value[0] != 42 {
			t.Fatal("SOCKS bridge changed bytes", err)
		}
	}
}
