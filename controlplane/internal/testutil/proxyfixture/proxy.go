// Package proxyfixture provides a loopback-only test peer for one fixed test origin.
package proxyfixture

import (
	"bufio"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

type Peer struct {
	Address       string
	Accepted      atomic.Int32
	Authenticated atomic.Int32
	RequireAuth   atomic.Bool
	listener      net.Listener
}

func (p *Peer) Close() { p.listener.Close() }

// Start answers either CONNECT or a SOCKS5 handshake. The only destination
// it can dial is the supplied loopback test listener, regardless of wire input.
func Start(t *testing.T, kind, origin, user, password string) *Peer {
	t.Helper()
	return StartTarget(t, kind, origin, origin, user, password)
}

// StartTarget expects a specific CONNECT or SOCKS5 destination, while forwarding
// the tunnel only to the supplied loopback fixture, never the wire destination.
func StartTarget(t *testing.T, kind, target, origin, user, password string) *Peer {
	t.Helper()
	host, _, err := net.SplitHostPort(origin)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		t.Fatal("fixture needs a loopback test server")
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	portN, _ := strconv.Atoi(port)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &Peer{Address: l.Addr().String(), listener: l}
	p.RequireAuth.Store(user != "" || password != "")
	t.Cleanup(p.Close)
	handle := func(c net.Conn) {
		defer c.Close()
		c.SetDeadline(time.Now().Add(8 * time.Second))
		r := bufio.NewReader(c)
		auth := p.RequireAuth.Load()
		switch kind {
		case "http":
			req, err := http.ReadRequest(r)
			if err != nil || req.Method != "CONNECT" || req.Host != target || req.Header.Get("Authorization") != "" {
				return
			}
			header := req.Header.Get("Proxy-Authorization")
			want := ""
			if auth {
				want = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
			}
			if header != want {
				io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
				return
			}
			io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		case "socks5":
			read := func(n int) []byte {
				b := make([]byte, n)
				if _, err := io.ReadFull(r, b); err != nil {
					return nil
				}
				return b
			}
			head := read(2)
			if len(head) != 2 || head[0] != 5 {
				return
			}
			methods := read(int(head[1]))
			// A cleared configuration must not even advertise password authentication.
			if !auth && (len(methods) != 1 || methods[0] != 0) {
				c.Write([]byte{5, 255})
				return
			}
			method := byte(0)
			if auth {
				method = 2
			}
			found := false
			for _, m := range methods {
				if m == method {
					found = true
				}
			}
			if !found {
				c.Write([]byte{5, 255})
				return
			}
			c.Write([]byte{5, method})
			if auth {
				h := read(2)
				if len(h) != 2 || h[0] != 1 {
					return
				}
				u := read(int(h[1]))
				n := read(1)
				if len(n) != 1 {
					return
				}
				pw := read(int(n[0]))
				if string(u) != user || string(pw) != password {
					c.Write([]byte{1, 1})
					return
				}
				c.Write([]byte{1, 0})
			}
			h := read(4)
			if len(h) != 4 || h[0] != 5 || h[1] != 1 || h[3] != 1 {
				return
			}
			ip := read(4)
			n := read(2)
			if !net.IP(ip).Equal(net.ParseIP(host)) || len(n) != 2 || int(n[0])*256+int(n[1]) != portN {
				return
			}
			c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
		default:
			return
		}
		p.Accepted.Add(1)
		if auth {
			p.Authenticated.Add(1)
		}
		dst, err := net.DialTimeout("tcp", origin, time.Second)
		if err != nil {
			return
		}
		defer dst.Close()
		done := make(chan struct{})
		go func() { io.Copy(dst, r); dst.(*net.TCPConn).CloseWrite(); close(done) }()
		io.Copy(c, dst)
		c.Close()
		<-done
	}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go handle(conn)
		}
	}()
	return p
}
