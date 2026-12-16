//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const replacementOldID = "9721ce48-746b-4556-8e17-02e07710c533"
const replacementNewID = "be86505d-7fba-42b9-9d26-de621420ba9a"

func TestInAgentSystemdUnit(t *testing.T) {
	for _, tc := range []struct {
		cgroups string
		want    bool
	}{
		{"4:cpu:/system.slice/opscairn-agent.service\n1:name=systemd:/system.slice/opscairn-agent.service\n", true},
		{"0::/system.slice/opscairn-agent.service\n", true},
		{"1:cpu:/system.slice/opscairn-agent.service\n", false},
		{"0::/system.slice/other.service\n", false},
		{"0::/system.slice/opscairn-agent.service/child\n", false},
		{"0::/user.slice/opscairn-agent.service\n", false},
		{"", false},
	} {
		if got := inAgentSystemdUnit(tc.cgroups); got != tc.want {
			t.Errorf("inAgentSystemdUnit(%q) = %v, want %v", tc.cgroups, got, tc.want)
		}
	}
}

func replacementTestDir(t *testing.T) string {
	t.Helper()
	// TempDir's numbered child uses 0777 and the caller's umask. Build the
	// private identity fixture explicitly, beneath a canonical temporary root.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "identity")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func replacementIdentity(t *testing.T, statePath, agentID string) map[string][]byte {
	t.Helper()
	ca := newTestCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(8), Subject: pkix.Name{CommonName: agentID},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(-time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	encodedKey, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	files := certPathsFor(statePath)
	contents := map[string][]byte{
		files.Cert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		files.Key:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encodedKey}),
		files.CA:   ca.pem,
	}
	for filename, content := range contents {
		if err := os.WriteFile(filename, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveState(statePath, &agentState{AgentID: agentID, Credential: "private-runtime-fixture"}); err != nil {
		t.Fatal(err)
	}
	contents[statePath], err = os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}

func TestReplacementBacksUpCompleteIdentityUnderOriginalLock(t *testing.T) {
	directory := replacementTestDir(t)
	statePath := filepath.Join(directory, "agent-state.json")
	old := replacementIdentity(t, statePath, replacementOldID)
	trust := trustReceiptPath(statePath)
	old[trust] = []byte(`{"revision":3,"sha256":"private-trust-fixture"}`)
	if err := os.WriteFile(trust, old[trust], 0600); err != nil {
		t.Fatal(err)
	}
	manager := filepath.Join(directory, "personal-space")
	if err := os.Mkdir(manager, 0700); err != nil {
		t.Fatal(err)
	}
	managerState := filepath.Join(manager, "active.json")
	if err := os.WriteFile(managerState, []byte("preserve-busy-mount-recovery"), 0600); err != nil {
		t.Fatal(err)
	}
	unlock, err := acquireIdentityLock(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	backup, err := beginReplacement(statePath, replacementOldID, "fresh-private-registration-token")
	if err != nil {
		t.Fatal(err)
	}
	for source, expected := range old {
		if _, err := os.Lstat(source); !os.IsNotExist(err) {
			t.Fatal("retired identity material remained at the live path")
		}
		filename := filepath.Join(backup, filepath.Base(source))
		actual, err := os.ReadFile(filename)
		if err != nil || !bytes.Equal(actual, expected) {
			t.Fatal("private backup does not preserve the exact identity", err)
		}
		if info, err := os.Lstat(filename); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("backup material is not private", err)
		}
	}
	if info, err := os.Stat(backup); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("backup directory is not private", err)
	}
	if other, err := acquireIdentityLock(statePath); err == nil {
		other()
		t.Fatal("moving identities released or replaced the process lock")
	}
	if content, err := os.ReadFile(managerState); err != nil || string(content) != "preserve-busy-mount-recovery" {
		t.Fatal("replacement changed personal-space recovery records", err)
	}
	attempt, err := readReplacementAttempt(statePath)
	if err != nil || attempt == nil || attempt.Phase != "registration_started" || !attempt.HadIdentity || attempt.BackupPath != backup {
		t.Fatal("replacement lacks a durable attempt record", err)
	}
	raw, _ := os.ReadFile(replacementMarker(statePath))
	if bytes.Contains(raw, []byte("fresh-private-registration-token")) || bytes.Contains(raw, []byte("private-runtime-fixture")) {
		t.Fatal("attempt metadata contains a credential")
	}
	if err := preflightReplacement(statePath, replacementOldID, "fresh-private-registration-token"); err == nil {
		t.Fatal("same unknown registration was admitted again")
	}
	replacementIdentity(t, statePath, replacementNewID)
	if err := finishReplacement(statePath, replacementOldID); err != nil {
		t.Fatal(err)
	}
	if err := checkLocalIdentity(statePath); err != nil {
		t.Fatal("saved new identity cannot be inspected without registering", err)
	}
	if err := preflightReplacement(statePath, replacementOldID, "different-token"); err == nil {
		t.Fatal("old command can replace the newly saved identity")
	}
}

func TestReplacementZeroIdentityAndExplicitFreshTokenContinuation(t *testing.T) {
	statePath := filepath.Join(replacementTestDir(t), "agent-state.json")
	unlock, err := acquireIdentityLock(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	first, err := beginReplacement(statePath, replacementOldID, "first-attempt")
	if err != nil {
		t.Fatal(err)
	}
	if conn, err := openAgentConnection(context.Background(), "127.0.0.1:1", statePath, "first-attempt", "missing-ca", false); err == nil {
		conn.Close()
		t.Fatal("ordinary install bypassed the unknown replacement attempt")
	}
	if _, err := beginReplacement(statePath, replacementOldID, "first-attempt"); err == nil {
		t.Fatal("unknown attempt repeated the same registration")
	}
	second, err := beginReplacement(statePath, replacementOldID, "explicitly-reissued-token")
	if err != nil || first == second {
		t.Fatal("explicit fresh command cannot continue a verified empty identity", err)
	}
	if _, err := os.Stat(filepath.Join(second, "previous-attempt.json")); err != nil {
		t.Fatal("continuation discarded the prior attempt metadata", err)
	}
	attempt, err := readReplacementAttempt(statePath)
	if err != nil || attempt.HadIdentity || attempt.BackupPath != second {
		t.Fatal("empty-identity continuation has misleading backup metadata", err)
	}
	key := certPathsFor(statePath).Key
	if err := os.WriteFile(key, []byte("partial-new-private-material"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := beginReplacement(statePath, replacementOldID, "another-fresh-token"); err == nil {
		t.Fatal("partial new identity was overwritten")
	}
	if content, err := os.ReadFile(key); err != nil || string(content) != "partial-new-private-material" {
		t.Fatal("partial new material was not preserved", err)
	}
}

func TestReplacementRejectsUnsafeIdentityWithoutChangingIt(t *testing.T) {
	for _, name := range []string{"wrong-id", "partial", "damaged-state", "damaged-cert", "file-permissions", "directory-permissions", "symlink-file", "hardlink-file", "symlink-directory"} {
		t.Run(name, func(t *testing.T) {
			directory := replacementTestDir(t)
			statePath := filepath.Join(directory, "agent-state.json")
			replacementIdentity(t, statePath, replacementOldID)
			if err := preflightReplacement(statePath, replacementOldID, "fresh-token"); err != nil {
				t.Fatal("unsafe-case fixture does not start from a valid identity", err)
			}
			expected := replacementOldID
			cert := certPathsFor(statePath).Cert
			switch name {
			case "wrong-id":
				expected = replacementNewID
			case "partial":
				if err := os.Remove(cert); err != nil {
					t.Fatal(err)
				}
			case "damaged-state":
				if err := os.WriteFile(statePath, []byte("invalid identity"), 0600); err != nil {
					t.Fatal(err)
				}
			case "damaged-cert":
				if err := os.WriteFile(cert, []byte("invalid certificate"), 0600); err != nil {
					t.Fatal(err)
				}
			case "file-permissions":
				if err := os.Chmod(statePath, 0644); err != nil {
					t.Fatal(err)
				}
			case "directory-permissions":
				if err := os.Chmod(directory, 0755); err != nil {
					t.Fatal(err)
				}
			case "symlink-file":
				if err := os.Rename(cert, cert+".external"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(cert+".external", cert); err != nil {
					t.Fatal(err)
				}
			case "hardlink-file":
				if err := os.Link(cert, cert+".external"); err != nil {
					t.Fatal(err)
				}
			case "symlink-directory":
				link := filepath.Join(t.TempDir(), "identity")
				if err := os.Symlink(directory, link); err != nil {
					t.Fatal(err)
				}
				statePath = filepath.Join(link, "agent-state.json")
			}
			if _, err := beginReplacement(statePath, expected, "fresh-token"); err == nil {
				t.Fatal("unsafe identity accepted")
			}
			if _, err := os.Stat(filepath.Join(directory, "identity-backups")); !os.IsNotExist(err) {
				t.Fatal("failed preflight moved or created identity backups")
			}
		})
	}
}
