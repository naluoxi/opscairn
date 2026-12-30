package paneltrust

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func TestOnlyCurrentSelfSignedRootsAreTrusted(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	makeRoot := func(from, to time.Time, authority, selfSigned bool) string {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		pub := &key.PublicKey
		if !selfSigned {
			other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			pub = &other.PublicKey
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Panel CA"},
			NotBefore: from, NotAfter: to, IsCA: authority, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		raw, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}))
	}
	before, after := now.Add(-time.Hour), now.Add(time.Hour)
	active := makeRoot(before, after, true, true)
	expired := makeRoot(before, now, true, true)
	want := x509.NewCertPool()
	want.AppendCertsFromPEM([]byte(active))
	for _, bundle := range []string{active, active + "\n" + expired, expired + active} {
		roots, err := Roots([]byte(bundle), now)
		if err != nil || !roots.Equal(want) {
			t.Fatal("unexpected trust anchors", err)
		}
	}
	for name, bundle := range map[string]string{
		"expired only":    expired,
		"non CA":          active + makeRoot(before, now, false, true),
		"not self signed": active + makeRoot(before, now, true, false),
		"not yet valid":   active + makeRoot(after, after.Add(time.Hour), true, true),
		"extra root":      active + expired + active,
		"garbage":         active + "garbage" + expired,
		"malformed":       "-----BEGIN CERTIFICATE-----\n???\n" + active,
	} {
		if _, err := Roots([]byte(bundle), now); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
