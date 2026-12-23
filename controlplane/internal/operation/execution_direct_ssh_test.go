package operation

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"golang.org/x/crypto/ssh"
)

// Exercise the real client handshake, TOFU pin, credential store and SSH
// channel. The loopback server acknowledges only the expected fixture probe.
func directSSHServer(t *testing.T) sshaccess.CreateRequest {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	target := sshaccess.CreateRequest{Name: "fixture target", Address: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "fixture", AuthType: "ssh_password", Password: "test-secret-never-forwarded"}
	cfg := &ssh.ServerConfig{PasswordCallback: func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if conn.User() != target.Username || string(password) != target.Password {
			return nil, errors.New("denied")
		}
		return nil, nil
	}}
	cfg.AddHostKey(signer)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				server, channels, requests, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					for req := range requests {
						var payload struct{ Command string }
						if req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil || !strings.Contains(payload.Command, "printf ssh-probe") || !strings.Contains(payload.Command, "/tmp") {
							_ = req.Reply(false, nil)
							continue
						}
						_ = req.Reply(true, nil)
						_, _ = channel.Write([]byte("ssh-probe"))
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
						break
					}
					_ = channel.Close()
				}
			}()
		}
	}()
	return target
}

func TestDirectPinnedSSH(t *testing.T) {
	f := newDirectFixture(t)
	s := f.s
	s.ssh = sshaccess.NewService(f.db, s.ids, s.vault, s.access, s.audit)
	target := directSSHServer(t)
	connection, err := s.ssh.Create(t.Context(), f.admin, 7, target)
	if err != nil {
		t.Fatal(err)
	}
	request := ExecutionRequest{HostID: 7, ConnectionID: connection.ID, CWD: "/tmp", Transport: "ssh", Command: "printf ssh-probe"}
	f.refused(t, f.next(), "execute_shell", request)
	if _, err := f.db.Exec("INSERT INTO ssh_connection_grants(user_id,host_id,connection_id) VALUES($1,7,$2)", f.call.Actor.ID, connection.ID); err != nil {
		t.Fatal(err)
	}
	targets := f.execute(t, "list_execution_targets", ExecutionRequest{HostID: 7})
	if !strings.Contains(string(targets), target.Name) || strings.Contains(string(targets), target.Password) {
		t.Fatalf("unavailable target or leaked credential %s", targets)
	}
	data := f.execute(t, "execute_shell", request)
	session := directSession(t, data)
	var result struct {
		ID idgen.ID `json:"execution_id"`
	}
	if json.Unmarshal(data, &result) != nil || result.ID == 0 || !strings.Contains(string(data), `"stdout":"ssh-probe"`) || strings.Contains(string(data), target.Password) {
		t.Fatalf("unexpected SSH result %s", data)
	}
	f.execute(t, "get_execution_output", ExecutionRequest{ExecutionID: result.ID})
	if _, err := f.db.Exec("UPDATE ssh_connections SET username='changed' WHERE id=$1", connection.ID); err != nil {
		t.Fatal(err)
	}
	f.refused(t, f.next(), "get_execution_output", ExecutionRequest{ExecutionID: result.ID})
	f.refused(t, f.next(), "execute_shell", ExecutionRequest{SessionID: session, Command: "printf ssh-probe"})
	f.refused(t, f.next(), "close_execution_session", ExecutionRequest{SessionID: session})
}
