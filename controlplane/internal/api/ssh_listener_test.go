package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"golang.org/x/crypto/ssh"
)

func TestGatewayListenerConfirmation(t *testing.T) {
	f := gateRoleFixture(t)
	const path = "/api/ssh-gateway/remote-listeners/policies"
	f.send(t, "GET", path, "", "", 401)
	f.send(t, "GET", path, "", f.memberLogin, 403)
	f.send(t, "PUT", path, "{}", f.memberLogin, 403)
	read := func() sshgate.ListenerPolicy {
		t.Helper()
		var out struct {
			Items []sshgate.ListenerPolicy `json:"items"`
		}
		if err := json.Unmarshal(f.send(t, "GET", path, "", f.adminLogin, 200).Body.Bytes(), &out); err != nil || len(out.Items) != 1 || out.Items[0].Version == "" || out.Items[0].ConnectionID != 22 {
			t.Fatal("missing SSH listener confirmation row", err)
		}
		return out.Items[0]
	}
	first := read()
	if first.ReverseAvailable || first.GatewayPorts != "" {
		t.Fatal("new SSH route has no confirmed sshd mode")
	}
	input := map[string]any{"connection_id": "22", "gateway_ports": "yes", "version": first.Version}
	put := func(code int) {
		t.Helper()
		b, _ := json.Marshal(input)
		f.send(t, "PUT", path, string(b), f.adminLogin, code)
	}
	put(400)
	input["gateway_ports"] = "no"
	input["ticket"] = f.challenge(t, "PUT", path, input)
	input["gateway_ports"] = "clientspecified"
	put(400) // a ticket for "no" cannot authorize "clientspecified"
	if read().Version != first.Version {
		t.Fatal("modified request accepted with the wrong ticket")
	}
	delete(input, "ticket")
	input["ticket"] = f.challenge(t, "PUT", path, input)
	put(204)
	put(409)
	saved := read()
	if saved.Version == first.Version || saved.GatewayPorts != "clientspecified" || !saved.ReverseAvailable {
		t.Fatal("confirmation not reflected on the route")
	}
	if _, err := f.db.Exec("UPDATE ssh_connections SET trust_version=gen_random_uuid() WHERE id=22"); err != nil {
		t.Fatal(err)
	}
	updated := read()
	if updated.ReverseAvailable || updated.GatewayPorts != "" || updated.Version == saved.Version {
		t.Fatal("new identity inherited a stale confirmation")
	}
	input["version"] = saved.Version
	put(409)
	delete(input, "ticket")
	input["version"] = updated.Version
	input["gateway_ports"] = "no"
	input["ticket"] = f.challenge(t, "PUT", path, input)
	put(204)
	input["version"] = read().Version
	delete(input, "ticket")
	input["gateway_ports"] = ""
	input["ticket"] = f.challenge(t, "PUT", path, input)
	put(204)
	if read().ReverseAvailable {
		t.Fatal("revocation did not clear confirmation")
	}
}

func checkGatewayReverse(t *testing.T, ctx context.Context, g *sshgate.Service, user *auth.User, settings sshgate.Settings, login, keyfile string) {
	t.Helper()
	if os.Getenv("OPSCAIRN_TEST_AGENT_HOST") != "" {
		t.Skip("requires a local Agent")
	}
	raw, err := os.ReadFile(keyfile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(raw)
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	c, err := gateDial(t, settings, login, ssh.PublicKeys(signer))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	endpoint := ln.Addr().(*net.TCPAddr)
	for _, tc := range []struct {
		Address string
		Port    uint32
	}{
		{"127.0.0.1", 0}, {"::", 31230}, {"0.0.0.0", 31231}, {"10.1.2.3", 31233}, {"localhost", uint32(endpoint.Port)},
	} {
		if ok, _, err := c.SendRequest("tcpip-forward", true, ssh.Marshal(tc)); err != nil || ok {
			t.Fatal("expected rejection for", tc, err)
		}
	}
	ln.Close()
	listener, err := c.ListenTCP(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	// The session list and the actual Agent socket must agree.
	hasListener := func(want int) {
		t.Helper()
		sessions, err := g.Sessions(ctx, user, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sessions {
			if len(s.Listeners) == want && (want == 0 || s.Listeners[0].Port == endpoint.Port && s.Listeners[0].Address == "127.0.0.1") {
				return
			}
		}
		t.Fatalf("expected %d listeners", want)
	}
	hasListener(1)
	socket, err := net.DialTimeout("tcp4", endpoint.String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	socket.SetDeadline(time.Now().Add(8 * time.Second))
	forwarded, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = socket.Write([]byte("tcp")); err != nil {
		t.Fatal(err)
	}
	if err = socket.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(forwarded); err != nil || string(data) != "tcp" {
		t.Fatal("request", err)
	}
	if _, err = forwarded.Write([]byte("reply")); err != nil {
		t.Fatal(err)
	}
	forwarded.Close()
	if data, err := io.ReadAll(socket); err != nil || string(data) != "reply" {
		t.Fatal("response after TCP EOF", err)
	}
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	hasListener(0)
	rebound, err := net.ListenTCP("tcp4", endpoint)
	if err != nil {
		t.Fatal("remote port still in use after cancellation", err)
	}
	rebound.Close()
}
