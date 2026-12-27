package api

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"golang.org/x/crypto/ssh"
)

// An SSH client can stop after probing the server or decline to unlock
// an accepted key. Neither is proof of an incorrect signature.
type testKeyResponse struct {
	ssh.AlgorithmSigner
	requested, cancel bool
}

func (s *testKeyResponse) SignWithAlgorithm(random io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	s.requested = true
	if s.cancel {
		return nil, errors.New("key unlock cancelled")
	}
	sig, err := s.AlgorithmSigner.SignWithAlgorithm(random, data, algorithm)
	if err == nil {
		clear(sig.Blob)
	}
	return sig, err
}

func TestSSHProtectionPublicKey(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	cfg.ListenIP = "127.0.0.1"
	settings := f.save(t, cfg)
	policy := f.protectionConfig(t)
	policy["mode"] = "enforce"
	policy["max_failures"] = 1
	f.writeProtection(t, protectionPath, policy, 200)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/ssh-gateway/keys"
	input := map[string]any{"name": "test", "public_key": string(ssh.MarshalAuthorizedKey(signer.PublicKey()))}
	input["ticket"] = f.challenge(t, "POST", path, input)
	raw, _ := json.Marshal(input)
	f.send(t, "POST", path, string(raw), f.adminLogin, 201)

	denied := 0
	login := f.admin.Username + "+1"
	checkDenied := func(offered ssh.Signer, cancel, wantSign bool, preceding ...ssh.Signer) {
		t.Helper()
		clientKey := &testKeyResponse{AlgorithmSigner: offered.(ssh.AlgorithmSigner), cancel: cancel}
		if client, err := gateDial(t, settings, login, ssh.PublicKeys(append(preceding, clientKey)...)); err == nil {
			client.Close()
			t.Fatal("unexpected successful login")
		}
		if clientKey.requested != wantSign {
			t.Fatalf("unexpected signature request: %v", clientKey.requested)
		}
		denied++
		f.waitLoginDenials(t, "source=127.0.0.1 tcp_peer=127.0.0.1", denied)
	}
	checkDenied(signer, true, true)
	f.configureCA(t, true, false)
	_, certificate, bareKey := f.signedLogin(t, f.certificateGrant(t, f.admin, 71))
	checkDenied(certificate, false, false) // Wrong principal for this certificate.
	checkDenied(certificate, false, false, bareKey)
	checkDenied(signer, true, true, bareKey)
	if p := f.bans(t, ""); p.Total != 0 {
		t.Fatalf("certificate probe or cancelled login counted as a failure: %+v", p)
	}
	client, err := gateDial(t, settings, login, ssh.PublicKeys(bareKey, signer))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	f.live(t, f.admin, 1)
	checkDenied(signer, false, true, bareKey)
	if p := f.bans(t, ""); len(p.Items) != 1 || p.Items[0].IP != "127.0.0.1" || p.Items[0].Reason != "publickey" {
		t.Fatalf("invalid RSA signature did not result in a ban: %+v", p)
	}
}

func TestSSHProtectionRejectedKeyOffers(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := gateConfig(t, f.gate, f.admin)
	cfg.ListenIP = "127.0.0.1"
	cfg.KeyboardInteractive = true
	settings := f.save(t, cfg)
	adminKey, _ := f.addKey(t)
	_, unknownKey := certificateRequest(t)
	login := f.member.Username + "+1"
	keys := ssh.PublicKeys(adminKey, unknownKey)
	const source = "source=127.0.0.1 tcp_peer=127.0.0.1"
	denied := 0
	reject := func(methods ...ssh.AuthMethod) {
		t.Helper()
		if c, err := gateDial(t, settings, login, methods...); err == nil {
			c.Close()
			t.Fatal("unexpected successful login")
		}
		denied++
		f.waitLoginDenials(t, source, denied)
	}

	// No offer, or switching to interactive authentication and cancelling
	// after unmatched keys, must leave the default observation window empty.
	reject()
	prompted := false
	reject(keys, ssh.KeyboardInteractive(func(_, _ string, _ []string, _ []bool) ([]string, error) {
		prompted = true
		return nil, errors.New("cancelled")
	}))
	if !prompted {
		t.Fatal("client did not switch to interactive authentication")
	}
	for i := 1; i <= 5; i++ {
		reject(keys)
		f.waitLoginDenials(t, source+" failure=key_rejected", i)
		p := f.bans(t, "")
		if i < 5 && p.Total != 0 {
			t.Fatalf("multiple offers inflated the count after %d connections: %+v", i, p)
		}
		if i == 5 && (len(p.Items) != 1 || p.Items[0].Kind != "observed" || p.Items[0].Reason != "key_rejected") {
			t.Fatalf("missing observation for five failed connections: %+v", p)
		}
	}
	c, err := gateDial(t, settings, f.admin.Username+"+1", ssh.PublicKeys(unknownKey, adminKey))
	if err != nil {
		t.Fatalf("observation blocked a successful login: %v", err)
	}
	c.Close()
	// Some clients send an empty password instead of disconnecting when
	// their prompt is dismissed. Keep the explicit failure reason.
	reject(keys, ssh.KeyboardInteractive(func(_, _ string, _ []string, _ []bool) ([]string, error) {
		return []string{""}, nil
	}))
	f.waitLoginDenials(t, source+" failure=password", 1)
}
