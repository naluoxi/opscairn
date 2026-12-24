package sshgate

import (
	"crypto/ed25519"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestGatewayAcceptsOneBareKey(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	parsed, err := parseKey(valid + " developer@laptop\n")
	if err != nil || ssh.FingerprintSHA256(parsed) != ssh.FingerprintSHA256(key) {
		t.Fatal("valid public key rejected")
	}
	for _, line := range []string{"", "not a key", "-----BEGIN OPENSSH PRIVATE KEY-----", valid + "\n" + valid, "no-pty " + valid, "ssh-rsa " + strings.Fields(valid)[1], "# comment\n" + valid} {
		if _, err := parseKey(line); err == nil {
			t.Error("accepted a non-bare public key")
		}
	}
}
