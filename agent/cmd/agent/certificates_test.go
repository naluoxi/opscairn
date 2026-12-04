package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestRenewedCertificateAtomicReloadAndRestart(t *testing.T) {
	ca := newTestCA(t)
	certificate, key := ca.leaf(t, true, false, false)
	serverCertificate, serverKey := ca.leaf(t, false, false, false)
	pair, err := tls.X509KeyPair(serverCertificate, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca.pem)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serials := make(chan string, 3)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
				secured := connection.(*tls.Conn)
				if secured.Handshake() == nil {
					serials <- secured.ConnectionState().PeerCertificates[0].SerialNumber.String()
					_, _ = io.Copy(secured, secured)
				}
			}()
		}
	}()
	cf := certPathsFor(filepath.Join(t.TempDir(), "agent-state.json"))
	for path, data := range map[string][]byte{cf.Cert: certificate, cf.Key: key, cf.CA: ca.pem} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	transport, err := mtlsCredentials(cf)
	if err != nil {
		t.Fatal(err)
	}
	dial := func(restarted bool) net.Conn {
		t.Helper()
		credential := transport
		if restarted {
			credential, err = mtlsCredentials(cf)
			if err != nil {
				t.Fatal(err)
			}
		}
		raw, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		connection, _, err := credential.ClientHandshake(context.Background(), listener.Addr().String(), raw)
		if err != nil {
			raw.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { connection.Close() })
		return connection
	}
	first := dial(false)
	if serial := <-serials; serial != "2" {
		t.Fatal("initial TLS identity changed")
	}
	oldPair, _ := tls.X509KeyPair(certificate, key)
	leaf, _ := x509.ParseCertificate(oldPair.Certificate[0])
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(99), Subject: pkix.Name{CommonName: "test-agent"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(45 * time.Minute),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca.cert, leaf.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	renewed := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := saveRenewedCertificate(cf, "test-agent", renewed); err != nil {
		t.Fatal(err)
	}
	for _, restarted := range []bool{false, true} {
		dial(restarted)
		if serial := <-serials; serial != "99" {
			t.Fatal("new TLS handshake did not load renewed identity")
		}
	}
	if _, err := first.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 1)
	if _, err := io.ReadFull(first, buffer); err != nil || buffer[0] != 'x' {
		t.Fatal("renewal interrupted existing TLS channel")
	}
	before, _ := os.ReadFile(cf.Cert)
	if err := saveRenewedCertificate(cf, "another-agent", renewed); err == nil {
		t.Fatal("accepted a mismatched identity")
	}
	after, _ := os.ReadFile(cf.Cert)
	retainedKey, _ := os.ReadFile(cf.Key)
	if !bytes.Equal(before, after) || !bytes.Equal(key, retainedKey) {
		t.Fatal("failed renewal modified certificate or private key")
	}
	info, err := os.Stat(cf.Cert)
	if err != nil {
		t.Fatal(err)
	}
	// Windows exposes file attributes here, not the NTFS access control list.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatal("renewed certificate permissions changed")
	}
}
