// Package paneltrust validates the root bundles distributed by OpsCairn to
// Agents and Workspace Connectors during CA rotation.
package paneltrust

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"time"
)

// Roots preserves the caller's original bytes for the trust receipt. In the
// transition phase the previous root may expire before everyone confirms
// the new one. Validate every root but trust only currently valid ones.
func Roots(bundle []byte, now time.Time) (*x509.CertPool, error) {
	if len(bundle) > 64<<10 {
		return nil, errors.New("Panel CA bundle too large")
	}
	pool := x509.NewCertPool()
	valid := false
	begin, end := []byte("-----BEGIN CERTIFICATE-----"), []byte("-----END CERTIFICATE-----")
	data := bytes.TrimSpace(bundle)
	for count := 0; len(data) > 0; count++ {
		body, rest, ok := bytes.Cut(data, end)
		if count >= 2 || !ok || !bytes.HasPrefix(body, begin) || bytes.Contains(body[len(begin):], begin) {
			return nil, errors.New("invalid Panel CA bundle")
		}
		block, _ := pem.Decode(data[:len(body)+len(end)])
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, errors.New("invalid Panel CA encoding")
		}
		ca, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !ca.BasicConstraintsValid || !ca.IsCA || !bytes.Equal(ca.RawIssuer, ca.RawSubject) ||
			ca.CheckSignatureFrom(ca) != nil || now.Before(ca.NotBefore) || !ca.NotBefore.Before(ca.NotAfter) {
			return nil, errors.New("invalid Panel CA")
		}
		if now.Before(ca.NotAfter) {
			pool.AddCert(ca)
			valid = true
		}
		data = bytes.TrimSpace(rest)
	}
	if !valid {
		return nil, errors.New("no valid Panel CA")
	}
	return pool, nil
}
