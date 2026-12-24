package sshaccess

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestReverseSSHForwardedEndpoint(t *testing.T) {
	l := sshListener{addr: netip.MustParseAddrPort("127.0.0.1:2345")}
	for _, m := range []forwardedTCP{
		{"127.0.0.2", 2345, "127.0.0.1", 4321},
		{"127.0.0.1", 2346, "127.0.0.1", 4321},
		{"127.0.0.1", 2345, "127.0.0.1", 0},
		{"127.0.0.1", 2345, "127.0.0.1", 65536},
		{"127.0.0.1", 2345, "localhost", 4321},
		{"127.0.0.1", 2345, "0.0.0.0", 4321},
	} {
		if _, err := l.origin(ssh.Marshal(m)); !errors.Is(err, ErrInvalid) {
			t.Fatal("incorrect forwarded endpoint accepted", m)
		}
	}
	l.addr = netip.MustParseAddrPort("[::]:2345")
	if _, err := l.origin(ssh.Marshal(forwardedTCP{"::1", 2345, "::ffff:127.0.0.1", 4321})); !errors.Is(err, ErrInvalid) {
		t.Fatal("IPv6-only listener accepted an IPv4 peer")
	}
}

// A real SSH exchange without binding an external test port. The server sends
// the actual connected address for a wildcard request, and accepts no sessions.
func TestReverseSSHNativeRequests(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := ssh.NewSignerFromKey(private)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(key)
	done := make(chan error, 1)
	go func() {
		done <- serveReverseSSH(raw, config)
	}()
	client, err := ssh.Dial("tcp", raw.Addr().String(), &ssh.ClientConfig{User: "user", HostKeyCallback: ssh.FixedHostKey(key.PublicKey())})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	l, err := bindSSH(client, netip.MustParseAddrPort("0.0.0.0:2345"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	stream, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if out, err := io.ReadAll(stream); err != nil || string(out) != "ping" || stream.RemoteAddr().String() != "127.0.0.1:4321" {
		t.Fatal("missing forwarded data or origin", err)
	}
	if _, err := io.WriteString(stream, "pong"); err != nil {
		t.Fatal(err)
	}
	if err := stream.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func serveReverseSSH(raw net.Listener, config *ssh.ServerConfig) error {
	conn, err := raw.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	server, sessions, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return err
	}
	defer server.Close()
	verify := func(name string) error {
		select {
		case <-sessions:
			return errors.New("unexpected session")
		case req := <-requests:
			var payload listenRequest
			if req == nil || req.Type != name || !req.WantReply || ssh.Unmarshal(req.Payload, &payload) != nil || payload.Address != "0.0.0.0" || payload.Port != 2345 {
				return errors.New("incorrect " + name)
			}
			return req.Reply(true, nil)
		}
	}
	if err := verify("tcpip-forward"); err != nil {
		return err
	}
	ch, reqs, err := server.OpenChannel("forwarded-tcpip", ssh.Marshal(forwardedTCP{"127.0.0.1", 2345, "127.0.0.1", 4321}))
	if err != nil {
		return err
	}
	go ssh.DiscardRequests(reqs)
	if _, err := io.WriteString(ch, "ping"); err != nil {
		return err
	}
	if err := ch.CloseWrite(); err != nil {
		return err
	}
	out, err := io.ReadAll(ch)
	if err != nil || string(out) != "pong" {
		return errors.New("response lost on half-close")
	}
	return verify("cancel-tcpip-forward")
}
