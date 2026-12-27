package api

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func (f *gateFixture) waitLoginDenials(t *testing.T, prefix string, count int) {
	t.Helper()
	var got int
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		err := f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='ssh_gateway.login'
 AND detail->>'outcome'='denied' AND starts_with(detail->>'context',$1)`, prefix).Scan(&got)
		if err != nil {
			t.Fatal(err)
		}
		if got == count {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected %d failed authentication events for %q, got %d", count, prefix, got)
}

// Each connection uses the same loopback peer. The reported source must be
// parsed before admitting the SSH handshake, accounting or opening a session.
func TestSSHProtectionLive(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	cfg.ListenIP = "127.0.0.1"
	cfg.KeyboardInteractive = true
	settings := f.save(t, cfg)
	addr := net.JoinHostPort(settings.PublicHost, strconv.Itoa(settings.PublicPort))
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(settings.HostKey))
	if err != nil {
		t.Fatal(err)
	}
	policy := f.protectionConfig(t)
	policy["proxy_enabled"] = true
	policy["trusted_proxies"] = []string{"127.0.0.1/32"}
	policy["max_failures"] = 2
	f.writeProtection(t, protectionPath, policy, 200)

	connect := func(ip string, v2 bool) net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if ip == "" {
			return c // Plain SSH, with no PROXY header.
		}
		header := fmt.Appendf(nil, "PROXY TCP4 %s 127.0.0.1 1234 %d\r\n", ip, settings.PublicPort)
		if v2 {
			header = append([]byte("\r\n\r\n\x00\r\nQUIT\n\x21\x11\x00\x0c"), net.ParseIP(ip).To4()...)
			header = append(header, 127, 0, 0, 1)
			header = binary.BigEndian.AppendUint16(header, 1234)
			header = binary.BigEndian.AppendUint16(header, uint16(settings.PublicPort))
		}
		if _, err := c.Write(header); err != nil {
			t.Fatal(err)
		}
		return c
	}
	login := func(ip string, v2 bool, user string, success bool, answers ...string) *ssh.Client {
		t.Helper()
		attempts := 0
		challenge := ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			attempts++
			if attempts > len(answers) || len(questions) != 1 {
				return nil, errors.New("unexpected prompt")
			}
			return []string{answers[attempts-1]}, nil
		})
		conn := connect(ip, v2)
		transport, channels, requests, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
			User: user + "+001+01", HostKeyCallback: ssh.FixedHostKey(hostKey),
			Auth: []ssh.AuthMethod{ssh.RetryableAuthMethod(challenge, max(1, len(answers)))},
		})
		if attempts != len(answers) || (err == nil) != success {
			t.Fatalf("unexpected proxy handshake result: attempts=%d, err=%v", attempts, err)
		}
		if err != nil {
			return nil
		}
		c := ssh.NewClient(transport, channels, requests)
		t.Cleanup(func() { c.Close() })
		return c
	}
	const observed = "192.0.2.45"
	const observedPrefix = "source=" + observed + " tcp_peer=127.0.0.1"
	user := f.admin.Username
	login("", false, user, false) // A trusted proxy must send its header.
	client := login(observed, false, user, true, "wrong", f.password)
	if row := f.live(t, f.admin, 1)[0]; row.SourceIP != observed {
		t.Fatalf("session used proxy IP: %q", row.SourceIP)
	}
	var logged bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_logs WHERE action='ssh_gateway.login'
 AND detail->>'outcome'='succeeded' AND starts_with(detail->>'context',$1))`, observedPrefix).Scan(&logged); err != nil || !logged {
		t.Fatal("successful login audit lost proxy attribution", err)
	}
	login(observed, true, user, false, "wrong", "wrong-again")
	f.waitLoginDenials(t, observedPrefix, 1)
	if f.bans(t, "").Total != 0 {
		t.Fatal("a successful connection or repeated prompts inflated the failure count")
	}
	login(observed, false, "missing-user", false, "wrong")
	f.waitLoginDenials(t, observedPrefix, 2)
	if p := f.bans(t, ""); len(p.Items) != 1 || p.Items[0].Kind != "observed" || p.Items[0].IP != observed {
		t.Fatalf("missing observation: %+v", p)
	}
	login(observed, true, user, true, f.password).Close()

	policy = f.protectionConfig(t)
	policy["mode"] = "enforce"
	policy["max_failures"] = 1
	f.writeProtection(t, protectionPath, policy, 200)
	const blocked = "192.0.2.46"
	const blockedPrefix = "source=" + blocked + " tcp_peer=127.0.0.1"
	login(blocked, true, user, false, "wrong")
	f.waitLoginDenials(t, blockedPrefix, 1)
	p := f.bans(t, "")
	if len(p.Items) != 1 || p.Items[0].Kind != "automatic" || p.Items[0].IP != blocked || p.Items[0].PeerIP != "127.0.0.1" {
		t.Fatalf("wrong ban following policy change: %+v", p)
	}
	c := connect(blocked, false)
	if n, err := c.Read(make([]byte, 1)); n > 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("banned source did not close before SSH banner: %v", err)
	}
	if hits := f.bans(t, ""); len(hits.Items) != 1 || hits.Items[0].Hits != 1 {
		t.Fatalf("missing pre-authentication ban hit: %+v", hits)
	}
	f.waitLoginDenials(t, blockedPrefix, 1) // Blocking a connection must not log another authentication failure.
	login("192.0.2.47", true, user, true, f.password).Close()
	if ok, _, err := client.SendRequest("keepalive@openssh.com", true, nil); err != nil || !ok {
		t.Fatal("policy hot reload interrupted active connection", err)
	}
	f.writeProtection(t, bansPath, map[string]any{"ip": blocked, "release_id": p.Items[0].ID}, 204)
	login(blocked, false, user, true, f.password).Close()

	// The same listener now treats loopback as an ordinary direct peer.
	policy = f.protectionConfig(t)
	policy["trusted_proxies"] = []string{"192.0.2.10/32"}
	f.writeProtection(t, protectionPath, policy, 200)
	login(blocked, false, user, false)
	login(blocked, true, user, false)
	login("", false, user, true, f.password).Close()
	if f.bans(t, "").Total != 0 {
		t.Fatal("invalid proxy headers counted as authentication failures")
	}
}

// A broken trust policy must not leave the old listener accepting connections.
func TestSSHProtectionPolicyReadFailure(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	settings := f.save(t, cfg)
	addr := net.JoinHostPort(settings.PublicHost, strconv.Itoa(settings.PublicPort))
	// Simulate a broken policy in this test's disposable schema.
	if _, err := f.db.Exec("ALTER TABLE ssh_gateway_protection RENAME TO unavailable_protection"); err != nil {
		t.Fatal(err)
	}
	waitState := func(state string) {
		t.Helper()
		for deadline := time.Now().Add(7 * time.Second); time.Now().Before(deadline); {
			got, err := f.gate.Settings(t.Context(), f.admin)
			if err != nil {
				t.Fatal(err)
			}
			if got.State == state {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("did not reach %s", state)
	}
	waitState("error")
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Fatal("stale gateway listener survived policy read failure")
	}
	if _, err := f.db.Exec("ALTER TABLE unavailable_protection RENAME TO ssh_gateway_protection"); err != nil {
		t.Fatal(err)
	}
	waitState("listening")
}
