package gateway

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestSSHKeepaliveRequiresBoundedReply(t *testing.T) {
	for _, respond := range []bool{false, true} {
		t.Run(map[bool]string{false: "silent-peer", true: "negative-reply-is-alive"}[respond], func(t *testing.T) {
			_, key, _ := ed25519.GenerateKey(rand.Reader)
			signer, _ := ssh.NewSignerFromKey(key)
			cfg := &ssh.ServerConfig{NoClientAuth: true}
			cfg.AddHostKey(signer)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer server.Close()
				go func() {
					for channel := range channels {
						channel.Reject(ssh.UnknownChannelType, "unused")
					}
				}()
				for request := range requests {
					if respond {
						request.Reply(false, nil)
					}
				}
			}()
			raw, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			cc, channels, requests, err := ssh.NewClientConn(raw, listener.Addr().String(), &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey())})
			if err != nil {
				t.Fatal(err)
			}
			conn := &sshConn{Conn: raw, client: ssh.NewClient(cc, channels, requests), stop: func() bool { return true }, done: make(chan struct{})}
			defer conn.Close()
			go conn.keepaliveWithTiming(20*time.Millisecond, 40*time.Millisecond)
			select {
			case <-conn.done:
				if respond {
					t.Fatal("negative keepalive reply treated as failure")
				}
			case <-time.After(250 * time.Millisecond):
				if !respond {
					t.Fatal("silent SSH peer did not close")
				}
			}
		})
	}
}
