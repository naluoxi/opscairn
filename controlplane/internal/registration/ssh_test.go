package registration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/pem"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"golang.org/x/crypto/ssh"
)

const testPassword = "fixture-only-ssh-password"

// Serve a real SSH transport over loopback. A registration check must never
// open a session, submit a command or enable forwarding.
func serveSSH(t *testing.T, keys map[string]ssh.PublicKey) int {
	t.Helper()
	_, host, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(host)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if c.User() == "password-user" && string(p) == testPassword {
				return nil, nil
			}
			return nil, errors.New("wrong password")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if want := keys[c.User()]; want != nil && bytes.Equal(want.Marshal(), key.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("wrong key")
		},
	}
	cfg.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				server, channels, requests, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for ch := range channels {
					t.Error("unexpected SSH channel during registration")
					ch.Reject(ssh.Prohibited, "authentication only")
				}
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); wg.Wait() })
	return listener.Addr().(*net.TCPAddr).Port
}

func id(t *testing.T, v any) idgen.ID {
	t.Helper()
	n, err := strconv.ParseInt(v.(string), 10, 64)
	if err != nil || n <= 0 {
		t.Fatal("invalid ID")
	}
	return idgen.ID(n)
}

func TestSSHManagedCredentials(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	host := f.run(t, aitools.AssetCreateTool, fields{"name": "asset-name", "address": "127.0.0.1"})
	keys := map[string]ssh.PublicKey{}
	credentials := map[string]any{}
	for _, alg := range []string{"ed25519", "rsa4096"} {
		args := fields{"name": alg, "username": alg}
		if alg != "ed25519" {
			args["algorithm"] = alg
		}
		key := f.run(t, aitools.CredentialGenerateSSHKeyTool, args)
		pub, comment, _, rest, err := ssh.ParseAuthorizedKey([]byte(key["public_key"].(string)))
		if err != nil || comment != "" || len(rest) != 0 || key["algorithm"] != alg || key["fingerprint"] != ssh.FingerprintSHA256(pub) {
			t.Fatal("invalid public key", alg)
		}
		read := f.run(t, aitools.CredentialGetPublicKeyTool, fields{"credential_id": key["credential_id"]})
		if read["public_key"] != key["public_key"] || read["username"] != alg {
			t.Fatal("key readback mismatch")
		}
		keys[alg] = pub
		credentials[alg] = key["credential_id"]
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "hidden-note", []byte("fixture-passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	imported, err := f.ssh.CreateCredential(ctx, f.actor, sshaccess.CredentialInput{Name: "imported", Username: "imported", PrivateKey: string(pem.EncodeToMemory(block)), Passphrase: "fixture-passphrase", Kind: "ssh_private_key"})
	if err != nil {
		t.Fatal(err)
	}
	pk := f.run(t, aitools.CredentialGetPublicKeyTool, fields{"credential_id": imported.ID})
	if pk["public_key"] != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) {
		t.Fatal("failed encrypted key extraction")
	}
	keys["imported"] = signer.PublicKey()
	credentials["imported"] = imported.ID
	port := serveSSH(t, keys)
	connect := func(name string) fields {
		return fields{"name": name, "host_id": host["host_id"], "address": "127.0.0.1", "port": port}
	}
	for account, credentialID := range credentials {
		args := connect(account)
		args["credential_id"] = credentialID
		data := f.run(t, aitools.AssetAddSSHConnectionTool, args)
		if data["test_status"] != "passed" {
			t.Fatalf("%s authentication failed", account)
		}
	}
	args := connect("password")
	args["username"], args["password"] = "password-user", testPassword
	receipt := f.run(t, aitools.AssetAddSSHConnectionTool, args)
	if receipt["test_status"] != "passed" {
		t.Fatal("password authentication failed")
	}
	duplicate, err := f.Execute(ctx, f.actor, call(t, aitools.AssetAddSSHConnectionTool, args), f.grant)
	if err != nil || !duplicate.Failed || !bytes.Contains(duplicate.Data, []byte("already_exists")) {
		t.Fatal("duplicate SSH connection accepted")
	}
	for _, name := range []string{aitools.CredentialGetPublicKeyTool, aitools.AssetAddSSHConnectionTool} {
		invalid := fields{}
		if name == aitools.AssetAddSSHConnectionTool {
			invalid = connect("reuse")
		}
		invalid["credential_id"] = receipt["credential_id"]
		out, err := f.Execute(ctx, f.actor, call(t, name, invalid), f.grant)
		if err == nil && !out.Failed {
			t.Fatal("password credential accepted as a key", name)
		}
	}
	if err := f.ssh.Delete(ctx, f.actor, id(t, host["host_id"]), id(t, receipt["connection_id"])); err != nil {
		t.Fatal(err)
	}
	credentialsList := f.run(t, aitools.CredentialListTool, fields{})["credentials"].([]any)
	if len(credentialsList) != 4 {
		t.Fatal("credential removed or duplicated")
	}
	var found bool
	for _, entry := range credentialsList {
		item := entry.(map[string]any)
		if len(item) != 4 {
			t.Fatal("unexpected credential fields")
		}
		if item["credential_id"] == receipt["credential_id"] && item["kind"] == "ssh_password" && item["name"] == "asset-name" {
			found = true
		}
	}
	if !found {
		t.Fatal("named password credential not retained")
	}
	var leaked bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM audit_logs WHERE detail::text LIKE ANY($1::text[]))
 OR EXISTS(SELECT FROM credentials WHERE encode(ciphertext,'escape') LIKE ANY($1::text[]))`, []string{"%" + testPassword + "%", "%PRIVATE KEY%", "%fixture-passphrase%", "%hidden-note%"}).Scan(&leaked); err != nil || leaked {
		t.Fatal("checking audit and ciphertext", err)
	}
}

func TestSSHRegistrationRollback(t *testing.T) {
	f := newFixture(t)
	host := f.run(t, aitools.AssetCreateTool, fields{"name": "rollback", "address": "127.0.0.1"})
	args := fields{"name": "test", "host_id": host["host_id"], "address": "127.0.0.1", "username": "password-user", "password": testPassword}
	// A real TCP listener with no SSH greeting stalls before host key discovery.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	args["port"] = listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	out, err := f.Execute(ctx, f.actor, call(t, aitools.AssetAddSSHConnectionTool, args), f.grant)
	if err == nil && !out.Failed || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("stalled host key probe did not time out")
	}
	args["port"] = serveSSH(t, nil)
	req := call(t, aitools.AssetAddSSHConnectionTool, args)
	revoked := f.grant
	revoked.CheckTx = func(context.Context, *sql.Tx) error { return errors.New("revoked") }
	if _, err := f.Execute(t.Context(), f.actor, req, revoked); !errors.Is(err, aitools.ErrContextRevoked) {
		t.Fatal("grant revoked during probe", err)
	}
	// Force an insert error after the managed password has been added.
	if _, err := f.db.Exec("ALTER TABLE ssh_connections ADD CONSTRAINT reject_test CHECK (name <> 'test')"); err != nil {
		t.Fatal(err)
	}
	out, err = f.Execute(t.Context(), f.actor, req, f.grant)
	if err != nil || !out.Failed || out.Stop {
		t.Fatal("expected a known rollback", err)
	}
	if len(f.run(t, aitools.CredentialListTool, fields{})["credentials"].([]any)) != 0 {
		t.Fatal("orphan credential left behind")
	}
	if _, err := f.db.Exec("ALTER TABLE ssh_connections DROP CONSTRAINT reject_test"); err != nil {
		t.Fatal(err)
	}
	args["password"] = "wrong-password"
	saved := f.run(t, aitools.AssetAddSSHConnectionTool, args)
	if saved["status"] != "created" || saved["test_status"] != "failed" {
		t.Fatal("failed post-save authentication did not preserve receipt")
	}
}
