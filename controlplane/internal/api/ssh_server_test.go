package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"golang.org/x/crypto/ssh"
)

var testANSIRegexp = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func stripTestANSI(b []byte) []byte {
	return testANSIRegexp.ReplaceAll(b, nil)
}

func gateVault(t *testing.T, accounts *auth.Service) *credential.Vault {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default().Auth
	cfg.CookieSecure = true
	if err = accounts.ConfigureSecurity(cfg, vault); err != nil {
		t.Fatal(err)
	}
	return vault
}

func gateConfig(t *testing.T, s *sshgate.Service, actor *auth.User) sshgate.Config {
	t.Helper()
	first, err := s.Settings(t.Context(), actor)
	if err != nil || first.Enabled || first.State != "disabled" {
		t.Fatal("SSH must start disabled", err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg := first.Config
	cfg.Enabled = true
	cfg.PublicHost = "127.0.0.1"
	cfg.PublicPort = port
	cfg.ListenPort = port
	return cfg
}

func saveGate(t *testing.T, s *sshgate.Service, accounts *auth.Service, actor *auth.User, session, password string, cfg sshgate.Config) sshgate.Settings {
	t.Helper()
	b, _ := json.Marshal(cfg)
	ticket, err := accounts.VerifyStepUp(t.Context(), actor.ID, session, auth.SSHServerScope(session, string(b), false), auth.Reauthentication{Password: password})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.Save(t.Context(), actor, session, cfg, false, ticket)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Enabled && saved.State != "listening" {
		t.Fatal(saved.State, saved.ErrorCode)
	}
	return saved
}

func gateRoleFixture(t *testing.T) *gateFixture {
	t.Helper()
	f := gatewayServerFixture(t)
	f.setSSHAccess(t, f.admin, true)
	f.setSSHAccess(t, f.member, true)
	return f
}

func gatewayServerFixture(t *testing.T) *gateFixture {
	t.Helper()
	f := gatewayFixture(t)
	hub := agentapi.NewHub()
	f.gate.Start(t.Context(), gateVault(t, f.accounts), hub, gateterm.New(f.db, f.access, hub, nil, f.accounts))
	t.Cleanup(f.gate.Close)
	if _, err := f.db.Exec(`INSERT INTO hosts(id,name) VALUES (11,'dev');
 INSERT INTO credentials(id,kind,ciphertext) VALUES (1,'ssh_password','fixture');
 INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
 VALUES(22,11,'test','127.0.0.1',22,'operator',1,'pin','ssh-ed25519')`); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *gateFixture) save(t *testing.T, cfg sshgate.Config) sshgate.Settings {
	t.Helper()
	return saveGate(t, f.gate, f.accounts, f.admin, f.adminLogin, f.password, cfg)
}

func (f *gateFixture) addKey(t *testing.T) (ssh.Signer, sshgate.Key) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	path := "/api/ssh-gateway/keys"
	in := map[string]any{"name": "client", "public_key": raw}
	in["ticket"] = f.challenge(t, "POST", path, in)
	b, _ := json.Marshal(in)
	var k sshgate.Key
	if json.Unmarshal(f.send(t, "POST", path, string(b), f.adminLogin, 201).Body.Bytes(), &k) != nil || k.ID <= 0 {
		t.Fatal("missing key")
	}
	return signer, k
}

func gateDial(t *testing.T, v sshgate.Settings, login string, methods ...ssh.AuthMethod) (*ssh.Client, error) {
	t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(v.HostKey))
	if err != nil {
		t.Fatal(err)
	}
	return ssh.Dial("tcp", net.JoinHostPort(v.PublicHost, strconv.Itoa(v.PublicPort)), &ssh.ClientConfig{User: login, Timeout: 4 * time.Second, HostKeyCallback: ssh.FixedHostKey(pub), Auth: methods})
}

func (f *gateFixture) live(t *testing.T, owner *auth.User, want int) []sshgate.Session {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for {
		rows, err := f.gate.Sessions(t.Context(), owner, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == want && (want == 0 || rows[0].ConnectionNumber != "") {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %d sessions, want %d", len(rows), want)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitClosed(t *testing.T, c *ssh.Client) {
	t.Helper()
	closed := make(chan struct{})
	go func() { _ = c.Wait(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(6 * time.Second):
		t.Fatal("revoked SSH transport still open")
	}
}

func TestGatewayServerPolicies(t *testing.T) {
	f := gateRoleFixture(t)
	ctx := t.Context()
	const root = "/api/ssh-gateway"
	f.send(t, "GET", root+"/settings", "", "", 401)
	f.send(t, "GET", root+"/settings", "", f.memberLogin, 403)
	f.send(t, "GET", root+"/sessions?all=true", "", f.memberLogin, 403)
	cfg := gateConfig(t, f.gate, f.admin)
	cfg.MaxConnectionsPerUser = 1
	path := root + "/settings"
	b, _ := json.Marshal(cfg)
	var input map[string]any
	if json.Unmarshal(b, &input) != nil {
		t.Fatal("config")
	}
	input["ticket"] = f.challenge(t, "PUT", path, input)
	b, _ = json.Marshal(input)
	var v sshgate.Settings
	if err := json.Unmarshal(f.send(t, "PUT", path, string(b), f.adminLogin, 200).Body.Bytes(), &v); err != nil || v.State != "listening" || v.HostKey == "" {
		t.Fatal(err, v.State)
	}
	f.send(t, "PUT", path, string(b), f.adminLogin, 409)
	f.send(t, "GET", root+"/targets?host_id=invalid", "", f.adminLogin, 400)
	f.send(t, "GET", root+"/targets", "", f.memberLogin, 200)
	signer, key := f.addKey(t)
	authKey := ssh.PublicKeys(signer)
	login := f.admin.Username + "+1"
	if c, err := gateDial(t, v, login, ssh.Password(f.password)); err == nil {
		c.Close()
		t.Fatal("plain password accepted")
	}
	if c, err := gateDial(t, v, f.member.Username+"+1", authKey); err == nil {
		c.Close()
		t.Fatal("wrong account")
	}
	c, err := gateDial(t, v, login, authKey)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	row := f.live(t, f.admin, 1)[0]
	if row.Fingerprint != key.Fingerprint || row.HostNumber != "001" || row.ConnectionNumber != "01" {
		t.Fatal("wrong binding")
	}
	f.live(t, f.member, 0)
	if err = f.gate.Disconnect(ctx, f.member, row.ID); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("other user could disconnect")
	}
	if second, err := gateDial(t, v, login, authKey); err == nil {
		defer second.Close()
		waitClosed(t, second)
	}
	session, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.RequestPty("xterm", 24, 80, nil); err != nil {
		t.Fatal(err)
	}
	if session.Start("true") == nil {
		t.Fatal("allowed exec with a PTY")
	}
	session.Close()
	f.send(t, "POST", root+"/sessions/"+row.ID+"/disconnect", "{}", f.adminLogin, 204)
	waitClosed(t, c)
	c, err = gateDial(t, v, login, authKey)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	f.live(t, f.admin, 1)
	revoke := fmt.Sprintf("%s/keys/%d/revoke", root, key.ID)
	ticket := f.challenge(t, "POST", revoke, map[string]any{})
	payload, _ := json.Marshal(map[string]string{"ticket": ticket})
	f.send(t, "POST", revoke, string(payload), f.adminLogin, 204)
	waitClosed(t, c)
	if c, err := gateDial(t, v, login, authKey); err == nil {
		c.Close()
		t.Fatal("revoked key reused")
	}
	rotate := root + "/rotate-host-key"
	input = map[string]any{"version": v.Version}
	input["ticket"] = f.challenge(t, "POST", rotate, input)
	b, _ = json.Marshal(input)
	var rotated sshgate.Settings
	if err = json.Unmarshal(f.send(t, "POST", rotate, string(b), f.adminLogin, 200).Body.Bytes(), &rotated); err != nil || rotated.Fingerprint == v.Fingerprint {
		t.Fatal("host key rotation", err)
	}
	cfg = rotated.Config
	cfg.Enabled = false
	if f.save(t, cfg).State != "disabled" {
		t.Fatal("disable did not stop listener")
	}
	if cl, err := net.DialTimeout("tcp", net.JoinHostPort(cfg.PublicHost, strconv.Itoa(cfg.PublicPort)), time.Second); err == nil {
		cl.Close()
		t.Fatal("still listening")
	}
}

func TestGatewayKeyboardInteractive(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	cfg.KeyboardInteractive = true
	v := f.save(t, cfg)
	signer, _ := f.addKey(t)
	login := f.admin.Username + "+001+01"
	setup, flow, err := f.accounts.BeginTOTP(t.Context(), f.admin.ID, f.adminLogin, auth.Reauthentication{Password: f.password})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.accounts.FinishTOTP(t.Context(), f.admin.ID, f.adminLogin, flow, passwordTestOTP(t, setup.Secret, -30*time.Second)); err != nil {
		t.Fatal(err)
	}
	challenge := func(code string) ssh.AuthMethod {
		return ssh.KeyboardInteractive(func(_, _ string, questions []string, echo []bool) ([]string, error) {
			if len(questions) != 1 || len(echo) != 1 || echo[0] {
				return nil, errors.New("invalid question")
			}
			if strings.HasPrefix(questions[0], "Password") {
				return []string{f.password}, nil
			}
			return []string{code}, nil
		})
	}
	var sessions int
	if err = f.db.QueryRow("SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if c, err := gateDial(t, v, login, ssh.Password(f.password)); err == nil {
		c.Close()
		t.Fatal("password downgrade")
	}
	if c, err := gateDial(t, v, login, challenge("invalid")); err == nil {
		c.Close()
		t.Fatal("bad code")
	}
	code := passwordTestOTP(t, setup.Secret, 0)
	c, err := gateDial(t, v, login, challenge(code))
	if err != nil {
		t.Fatal(err)
	}
	if f.live(t, f.admin, 1)[0].Method != "keyboard-interactive" {
		t.Fatal("wrong method")
	}
	c.Close()
	f.live(t, f.admin, 0)
	if c, err = gateDial(t, v, login, challenge(code)); err == nil {
		c.Close()
		t.Fatal("OTP replay")
	}
	// An enrolled account can always sign in with its registered key
	// without an interactive callback, even after using its current OTP.
	c, err = gateDial(t, v, login, ssh.PublicKeys(signer))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if f.live(t, f.admin, 1)[0].Method != "publickey" {
		t.Fatal("missing signed key")
	}
	var after int
	if err = f.db.QueryRow("SELECT count(*) FROM sessions").Scan(&after); err != nil || after != sessions {
		t.Fatal("SSH created web sessions", err)
	}
	if _, err = f.db.Exec("UPDATE users SET security_version=security_version+1 WHERE id=$1", f.admin.ID); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c)
}

// Run with OPSCAIRN_TEST_AGENT_BINARY and an OpenSSH client for an
// end-to-end interactive shell over real mTLS. No system SSH config or
// personal ssh-agent identities are used.
func TestGatewayOpenSSHAgent(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH unavailable")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen unavailable")
	}
	f := newTerminalFixture(t, true)
	term, user, _ := gateAgent(t, f)
	ids, _ := idgen.New(991)
	access := authz.NewService(f.db, f.auth, ids)
	gate := sshgate.New(f.db, ids, f.auth, access)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	gate.Start(ctx, gateVault(t, f.auth), f.hub, term)
	defer gate.Close()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "gate-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := f.auth.Authenticate(ctx, admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := access.UpdateUser(ctx, admin, user.ID, "user", true, new(true)); err != nil {
		t.Fatal(err)
	}
	cfg := gateConfig(t, gate, admin)
	v := saveGate(t, gate, f.auth, admin, session, password, cfg)
	dir := t.TempDir()
	file := filepath.Join(dir, "key")
	if err = exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", file).Run(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.db.Exec(`INSERT INTO ssh_gateway_keys(id,user_id,name,algorithm,fingerprint,public_key) VALUES($1,$2,'test',$3,$4,$5)`,
		ids.NewID(), user.ID, key.Type(), ssh.FingerprintSHA256(key), key.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	known := filepath.Join(dir, "known_hosts")
	if err = os.WriteFile(known, []byte(fmt.Sprintf("[127.0.0.1]:%d %s\n", cfg.ListenPort, v.HostKey)), 0600); err != nil {
		t.Fatal(err)
	}
	client := func(prefix string, options ...string) *exec.Cmd {
		args := []string{"-F", "/dev/null", "-i", file, "-p", strconv.Itoa(cfg.ListenPort),
			"-o", "UserKnownHostsFile=" + known, "-o", "GlobalKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=yes",
			"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "ControlPath=none"}
		args = append(args, options...)
		return exec.CommandContext(ctx, "ssh", append(args, user.Username+prefix+"@127.0.0.1")...)
	}
	for _, tc := range []struct{ prefix, selection string }{{"+1+1", ""}, {"+001", ""}, {"", "/security\r001+01\r"}} {
		cmd := client(tc.prefix, "-tt")
		cmd.Stdin = strings.NewReader(tc.selection + "printf 'OPS_%s ' GATE; stty size; exit 7\n")
		out, err := cmd.CombinedOutput()
		plain := stripTestANSI(out)
		var exit *exec.ExitError
		warning := []byte("WARNING: TOTP is disabled")
		if tc.prefix != "" {
			if bytes.Count(plain, warning) != 1 || !bytes.HasPrefix(bytes.TrimLeft(plain, " "), append([]byte("[!] "), warning...)) {
				t.Fatalf("expected one TOTP warning before remote PTY for %q: %.300q", tc.prefix, plain)
			}
		} else {
			if bytes.Count(plain, warning) < 1 || !bytes.Contains(plain, []byte("/ __ \\____")) {
				t.Fatalf("expected TOTP warning and logo in menu for %q: %.300q", tc.prefix, plain)
			}
		}
		if !errors.As(err, &exit) || exit.ExitCode() != 7 || !bytes.Contains(out, []byte("OPS_GATE 24 80")) {
			t.Fatalf("OpenSSH terminal %q: %v %.300q", tc.prefix, err, out)
		}
	}
	t.Run("non-interactive", func(t *testing.T) {
		content := bytes.Repeat([]byte{0, 1, 2, 3, 13, 10, 127, 128, 255}, 50000)
		cmd := client("+001+01", "-T")
		cmd.Args = append(cmd.Args, "cat; printf 'private-stream-marker' >&2; exit 37")
		cmd.Stdin = bytes.NewReader(content)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 37 || !bytes.Equal(content, out) || stderr.String() != "private-stream-marker" {
			t.Fatalf("wrong streams or exit: %v, stdout %d, stderr %d", err, len(out), stderr.Len())
		}
		cmd = client("+001", "-T")
		cmd.Stdin = strings.NewReader("printf batch; exit 0\n")
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "batch" {
			t.Fatalf("piped shell: %v (%d bytes)", err, len(out))
		}
		for _, tc := range []struct {
			login, arg string
			flags      []string
		}{
			{"", "true", []string{"-T"}}, {"", "sftp", []string{"-s"}}, {"+001", "other", []string{"-s"}},
		} {
			cmd := client(tc.login, tc.flags...)
			cmd.Args = append(cmd.Args, tc.arg)
			if err := cmd.Run(); err == nil {
				t.Fatal("accepted unsupported or unbound session")
			}
		}
		var logged, leaked bool
		if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_logs start_event JOIN audit_logs end_event
            ON start_event.detail->>'operation_id'=end_event.detail->>'operation_id'
            WHERE start_event.action='ssh_gateway.exec.open' AND end_event.action='ssh_gateway.exec.close'
            AND end_event.detail->>'context' LIKE '%exit=37 %'),
		 EXISTS(SELECT 1 FROM audit_logs WHERE detail::text LIKE '%private-stream-marker%')`).Scan(&logged, &leaked); err != nil || !logged || leaked {
			t.Fatal("missing status or leaked command in SSH audit", err)
		}
	})
	t.Run("sftp", func(t *testing.T) {
		if os.Getenv("OPSCAIRN_TEST_AGENT_HOST") != "" {
			t.Skip("shared temporary directory requires local Agent")
		}
		// scp checks the subsystem exit code. Close stdin immediately after
		// SSH_FXP_INIT and verify the complete SSH_FXP_VERSION and status.
		probe := client("+001+01", "-s")
		probe.Args = append(probe.Args, "sftp")
		probe.Stdin = bytes.NewReader([]byte{0, 0, 0, 5, 1, 0, 0, 0, 3})
		reply, err := probe.Output()
		if err != nil || len(reply) < 9 || int(binary.BigEndian.Uint32(reply)) != len(reply)-4 || reply[4] != 2 {
			t.Fatalf("SFTP response or exit after EOF: bytes=%d err=%v", len(reply), err)
		}
		if _, err := exec.LookPath("sftp"); err != nil {
			t.Skip("sftp unavailable")
		}
		dir := t.TempDir()
		data := bytes.Repeat([]byte{0, 1, 13, 10, 255}, 25000)
		if err := os.WriteFile(filepath.Join(dir, "src"), data, 0600); err != nil {
			t.Fatal(err)
		}
		// Reuse the exact same identity, host key and port as the SSH client.
		sshCmd := client("+001+01")
		args := append([]string{"-b", "-"}, sshCmd.Args[1:]...)
		for i, arg := range args {
			if arg == "-p" {
				args[i] = "-P"
			}
		}
		cmd := exec.CommandContext(ctx, "sftp", args...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(fmt.Sprintf("cd %q\nput src upload\nrename upload remote\nget remote dst\nrm remote\n", dir))
		if err := cmd.Run(); err != nil {
			t.Fatalf("SFTP transfer failed: %v", err)
		}
		copy, err := os.ReadFile(filepath.Join(dir, "dst"))
		if err != nil || !bytes.Equal(copy, data) {
			t.Fatal("SFTP binary round trip", err)
		}
	})
	t.Run("direct-tcpip", func(t *testing.T) {
		if os.Getenv("OPSCAIRN_TEST_AGENT_HOST") != "" {
			t.Skip("loopback fixture requires a local Agent")
		}
		port := strconv.Itoa(replyAfterEOF(t))
		cmd := client("+001+01", "-W", "localhost:"+port)
		cmd.Stdin = strings.NewReader("ping")
		if out, err := cmd.Output(); err != nil || string(out) != "pong" {
			t.Fatalf("response after OpenSSH stdin EOF: %v %.80q", err, out)
		}
		for _, tc := range []struct{ login, dest string }{
			{"", "127.0.0.1"}, {"+1+1", "invalid.example"}, {"+1+1", "169.254.1.1"},
		} {
			cmd := client(tc.login, "-W", tc.dest+":"+port)
			cmd.Env = append(os.Environ(), "LC_ALL=C")
			if out, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte("administratively prohibited")) {
				t.Fatalf("expected direct-tcpip rejection: %v %.200q", err, out)
			}
		}
		var logged bool
		if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_logs WHERE action='ssh_gateway.forward.open'
			AND detail->>'context' LIKE $1)`, "%destination=127.0.0.1:"+port+"%").Scan(&logged); err != nil || !logged {
			t.Fatal("missing forward audit", err)
		}
	})
	t.Run("remote-forward", func(t *testing.T) {
		checkGatewayReverse(t, ctx, gate, user, v, user.Username+"+001+01", file)
	})
}

func TestGatewayOfflineAgentCannotSelectSSH(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES('offline',11,'first')`); err != nil {
		t.Fatal(err)
	}
	v := f.save(t, cfg)
	signer, _ := f.addKey(t)
	routes, err := f.gate.Targets(t.Context(), f.admin, 0)
	if err != nil || len(routes) != 2 || routes[1].Availability != "offline" {
		t.Fatal("selection lost the offline route", err)
	}
	dial := func(suffix string) *ssh.Client {
		t.Helper()
		c, err := gateDial(t, v, f.admin.Username+suffix, ssh.PublicKeys(signer))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	// The abbreviated connection has no target until an interactive selection.
	c := dial("+1")
	session, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if session.Shell() == nil {
		t.Fatal("shell without a PTY")
	}
	rows, err := f.gate.Sessions(t.Context(), f.admin, false)
	if err != nil || len(rows) != 1 || rows[0].ConnectionNumber != "" {
		t.Fatal("offline route caused fallback", err)
	}
	session.Close()
	c.Close()
	f.live(t, f.admin, 0)
	waitClosed(t, dial("+1+2"))
	c = dial("+1+1")
	f.live(t, f.admin, 1)
	if _, err = f.db.Exec("UPDATE ssh_connections SET trust_version=gen_random_uuid() WHERE id=22"); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c)
}

func TestGatewayBindFailureAndRecovery(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	occupied, err := net.Listen("tcp4", net.JoinHostPort(cfg.ListenIP, strconv.Itoa(cfg.ListenPort)))
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	input := map[string]any{}
	b, _ := json.Marshal(cfg)
	if err = json.Unmarshal(b, &input); err != nil {
		t.Fatal(err)
	}
	path := "/api/ssh-gateway/settings"
	input["ticket"] = f.challenge(t, "PUT", path, input)
	b, _ = json.Marshal(input)
	var v sshgate.Settings
	if err = json.Unmarshal(f.send(t, "PUT", path, string(b), f.adminLogin, 200).Body.Bytes(), &v); err != nil || v.ErrorCode != "bind_failed" || v.State != "error" {
		t.Fatal("bind failure not reported", err)
	}
	endpoint, err := f.gate.Endpoint(t.Context(), f.admin)
	if err != nil || endpoint.Enabled {
		t.Fatal("published a failed listener")
	}
	occupied.Close()
	deadline := time.Now().Add(6 * time.Second)
	for {
		endpoint, err = f.gate.Endpoint(t.Context(), f.admin)
		if err != nil {
			t.Fatal(err)
		}
		if endpoint.Enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("listener did not recover")
		}
		time.Sleep(40 * time.Millisecond)
	}
	if endpoint.HostKey != v.HostKey {
		t.Fatal("changed host key on bind retry")
	}
	cfg = v.Config
	cfg.Enabled = false
	off := f.save(t, cfg)
	cfg = off.Config
	cfg.Enabled = true
	if f.save(t, cfg).HostKey != v.HostKey {
		t.Fatal("changed host key on enable")
	}
}

func TestGatewayLocaleEnvAndFallback(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	v := f.save(t, cfg)
	signer, _ := f.addKey(t)
	authKey := ssh.PublicKeys(signer)

	// 1. SendEnv LANG=zh_CN.UTF-8 overrides empty account preference.
	t.Run("ssh env overrides preference", func(t *testing.T) {
		c, err := gateDial(t, v, f.admin.Username+"+001+01", authKey)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var out bytes.Buffer
		s.Stdout = &out
		if err := s.Setenv("LANG", "zh_CN.UTF-8"); err != nil {
			t.Fatal(err)
		}
		if err := s.RequestPty("xterm-256color", 24, 80, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Shell(); err != nil {
			t.Fatal(err)
		}
		_ = s.Wait()
		plain := string(stripTestANSI(out.Bytes()))
		if !strings.Contains(plain, "已通过 OpsCairn 连接") || !strings.Contains(plain, "当前账号未启用 TOTP") {
			t.Fatalf("expected zh-CN direct connect output, got: %q", plain)
		}
	})

	// 2. Saved account locale preference used when SSH sends no LANG.
	t.Run("account preference fallback", func(t *testing.T) {
		if _, err := f.db.Exec(`INSERT INTO user_locale_preferences(user_id, locale) VALUES($1, 'zh-CN')
			ON CONFLICT(user_id) DO UPDATE SET locale=EXCLUDED.locale`, f.admin.ID); err != nil {
			t.Fatal(err)
		}
		c, err := gateDial(t, v, f.admin.Username+"+001+01", authKey)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var out bytes.Buffer
		s.Stdout = &out
		if err := s.RequestPty("xterm-256color", 24, 80, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Shell(); err != nil {
			t.Fatal(err)
		}
		_ = s.Wait()
		plain := string(stripTestANSI(out.Bytes()))
		if !strings.Contains(plain, "已通过 OpsCairn 连接") {
			t.Fatalf("expected saved zh-CN preference fallback, got: %q", plain)
		}
	})

	// 3. Non-interactive exec stays byte-clean even when SendEnv LANG is sent.
	t.Run("non-interactive env stays clean", func(t *testing.T) {
		c, err := gateDial(t, v, f.admin.Username+"+001+01", authKey)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var out bytes.Buffer
		s.Stdout = &out
		if err := s.Setenv("LANG", "zh_CN.UTF-8"); err != nil {
			t.Fatal(err)
		}
		if err := s.Start("echo hi"); err == nil {
			_ = s.Wait()
		}
		if out.Len() != 0 {
			t.Fatalf("non-interactive exec must not print UI/banner bytes: %q", out.Bytes())
		}
	})
}
