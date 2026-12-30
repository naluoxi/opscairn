package pki

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"
)

func TestClientCertificateKeepsKeyAndAuthorityLifetime(t *testing.T) {
	ca, err := generateCA()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca.Cert.NotAfter = now.Add(10 * 24 * time.Hour).Truncate(time.Second)
	certificate, err := ca.IssueClientCertForKey("renewal-agent", &key.PublicKey, now)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(certificate))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	after, _ := x509.MarshalPKIXPublicKey(leaf.PublicKey)
	if !bytes.Equal(before, after) || leaf.Subject.CommonName != "renewal-agent" || leaf.NotAfter.After(ca.Cert.NotAfter) {
		t.Fatal("renewal changed identity/key or exceeded issuer lifetime")
	}
	s := authoritySnapshot{authorities: map[int64]*CA{1: ca}}
	s.activeID.Int64 = 1
	if s.needsRenewal(leaf, 1, now) {
		t.Fatal("a leaf capped by its issuer must not prevent trust distribution")
	}
	s.activeID.Int64 = 2
	if !s.needsRenewal(leaf, 1, now) {
		t.Fatal("cutover did not require renewal")
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encodeECKey(key)})
	if _, err := tls.X509KeyPair([]byte(certificate), keyPEM); err != nil {
		t.Fatal("renewal does not work with the original private key")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca.CertPool(), CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ca.IssueClientCertForKey("renewal-agent", &key.PublicKey, ca.Cert.NotAfter); err == nil {
		t.Fatal("expired CA signed a new certificate")
	}
}
