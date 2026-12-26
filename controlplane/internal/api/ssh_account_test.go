package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"golang.org/x/crypto/ssh"
)

func TestGatewayAccountSwitch(t *testing.T) {
	f := gatewayServerFixture(t)
	ctx := t.Context()
	cfg := gateConfig(t, f.gate, f.admin)
	cfg.KeyboardInteractive = true
	v := f.save(t, cfg)
	f.configureCA(t, true, false)
	key, _ := f.addKey(t)
	grant := f.certificateGrant(t, f.admin, 850)
	login := f.admin.Username + "+001+01"
	path := fmt.Sprintf("/api/users/%d", f.admin.ID)
	password := ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
		if len(questions) != 1 || questions[0] != "Password: " {
			return nil, errors.New("unexpected challenge")
		}
		return []string{f.password}, nil
	})
	denied := func(method ssh.AuthMethod) {
		t.Helper()
		if c, err := gateDial(t, v, login, method); err == nil {
			c.Close()
			t.Fatal("authenticated despite disabled SSH access")
		}
	}
	// Both migrated and newly provisioned administrators must opt in.
	users := f.send(t, "GET", "/api/users", "", f.adminLogin, 200)
	var rows []struct {
		SSH *bool `json:"ssh_access_enabled"`
	}
	if json.Unmarshal(users.Body.Bytes(), &rows) != nil || len(rows) != 2 {
		t.Fatal("unexpected accounts")
	}
	for _, row := range rows {
		if row.SSH == nil || *row.SSH {
			t.Fatal("SSH access was not off by default")
		}
	}
	f.send(t, "PATCH", path, `{"role":"admin","enabled":true,"ssh_access_enabled":true}`, f.memberLogin, 403)
	denied(ssh.PublicKeys(key))
	denied(password)
	f.setSSHAccess(t, f.admin, true)
	// Clients that predate the new field must not reset it.
	f.send(t, "PATCH", path, `{"role":"admin","enabled":true}`, f.adminLogin, 204)
	_, cert, _ := f.signedLogin(t, grant)
	clients := []*ssh.Client{}
	for _, method := range []ssh.AuthMethod{ssh.PublicKeys(key), password, ssh.PublicKeys(cert)} {
		c, err := gateDial(t, v, login, method)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		clients = append(clients, c)
		// Interactive sessions warn before an upstream connection attempt,
		// including when that connection is unavailable.
		shell, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		shell.Stdout = &out
		if err = shell.RequestPty("xterm", 24, 80, nil); err != nil {
			t.Fatal(err)
		}
		if err = shell.Shell(); err != nil {
			t.Fatal(err)
		}
		_ = shell.Wait()
		plain := stripTestANSI(out.Bytes())
		if !bytes.Contains(plain, []byte("WARNING: TOTP is disabled")) || !bytes.Contains(plain, []byte("public internet")) {
			t.Fatalf("missing interactive TOTP warning: %q", plain)
		}
		if !bytes.HasPrefix(bytes.TrimLeft(plain, " "), []byte("[!] WARNING: TOTP is disabled")) {
			t.Fatalf("TOTP warning should appear before upstream output: %q", plain)
		}
	}
	f.live(t, f.admin, 3)
	f.setSSHAccess(t, f.admin, false)
	// Leases must already be gone at commit, without waiting for the watchdog.
	var remaining int
	if err := f.db.QueryRow("SELECT count(*) FROM ssh_gateway_sessions WHERE user_id=$1", f.admin.ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("active leases after disable", remaining, err)
	}
	denied(ssh.PublicKeys(key))
	denied(ssh.PublicKeys(cert))
	denied(password)
	req, _ := certificateRequest(t)
	if _, err := f.gate.IssueCertificate(ctx, grant, req); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("issued certificate without SSH access", err)
	}
	if targets, err := f.gate.Targets(ctx, f.admin, 0); err != nil || len(targets) != 0 {
		t.Fatal("listed routes despite disabled SSH", err)
	}
	if allowed, err := f.access.CanUseSSH(ctx, f.admin, 11, 22); err != nil || !allowed {
		t.Fatal("lost web SSH permission", err)
	}
	if ep, err := f.gate.Endpoint(ctx, f.admin); err != nil || ep.Enabled || ep.HostKey != "" {
		t.Fatal("exposed gateway endpoint", err)
	}
	// The same browser session and grant are still usable. Old SSH sessions
	// stay disconnected across a rapid switch back on.
	f.setSSHAccess(t, f.admin, true)
	for _, c := range clients {
		waitClosed(t, c)
	}
	if _, err := f.gate.IssueCertificate(ctx, grant, req); err != nil {
		t.Fatal("unrelated OAuth grant invalidated", err)
	}
	c, err := gateDial(t, v, login, ssh.PublicKeys(key))
	if err != nil {
		t.Fatal("lost personal key", err)
	}
	defer c.Close()
	f.live(t, f.admin, 1)
	// A different Panel may not have a local wakeup hook.
	if _, err := f.db.Exec("UPDATE users SET ssh_access_enabled=false WHERE id=$1", f.admin.ID); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c)
}
