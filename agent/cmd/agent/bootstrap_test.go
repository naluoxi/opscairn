package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

type enrollmentTLSFixture struct {
	agentv1.UnimplementedAgentChannelServer
	calls    atomic.Int32
	trusted  atomic.Int64
	response *agentv1.EnrollResponse
}

func (s *enrollmentTLSFixture) RenewCertificate(ctx context.Context, req *agentv1.RenewCertificateRequest) (*agentv1.RenewCertificateResponse, error) {
	p, _ := peer.FromContext(ctx)
	if p == nil || len(p.AuthInfo.(credentials.TLSInfo).State.VerifiedChains) == 0 {
		return nil, context.Canceled
	}
	s.trusted.Store(req.TrustedRevision)
	return &agentv1.RenewCertificateResponse{TrustRevision: 9, CaBundlePem: s.response.CaCertPem}, nil
}

func (s *enrollmentTLSFixture) Enroll(ctx context.Context, req *agentv1.EnrollRequest) (*agentv1.EnrollResponse, error) {
	s.calls.Add(1)
	return s.response, nil
}
func (s *enrollmentTLSFixture) Connect(stream grpc.BidiStreamingServer[agentv1.AgentMessage, agentv1.ControlMessage]) error {
	p, ok := peer.FromContext(stream.Context())
	if !ok {
		return nil
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || info.State.PeerCertificates[0].Subject.CommonName != "test-agent" {
		return nil
	}
	if _, err := stream.Recv(); err != nil {
		return err
	}
	return stream.Send(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_ServerHello{ServerHello: &agentv1.ServerHello{ServerVersion: "mtls-confirmed"}}})
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "isolated-test-ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}
func (ca testCA) leaf(t *testing.T, client, expired, wrongName bool) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "test-agent"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	if client {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	} else {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		if wrongName {
			template.IPAddresses = nil
			template.DNSNames = []string{"wrong.invalid"}
		}
	}
	if expired {
		template.NotAfter = time.Now().Add(-time.Minute)
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
func tlsEnrollmentServer(t *testing.T, ca testCA, expired, wrongName bool) (string, *enrollmentTLSFixture) {
	t.Helper()
	cert, key := ca.leaf(t, false, expired, wrongName)
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	clientCert, clientKey := ca.leaf(t, true, false, false)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca.pem)
	service := &enrollmentTLSFixture{response: &agentv1.EnrollResponse{AgentId: "test-agent", RuntimeCredential: "isolated-test-only", CaCertPem: string(ca.pem), ClientCertPem: string(clientCert), ClientKeyPem: string(clientKey)}}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven, MinVersion: tls.VersionTLS12})))
	agentv1.RegisterAgentChannelServer(server, service)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	go server.Serve(listener)
	return listener.Addr().String(), service
}
func TestAgentAcceptsTransitionAfterPreviousRootExpiry(t *testing.T) {
	ca, previous := newTestCA(t), newTestCA(t)
	current := x509.NewCertPool()
	current.AddCert(ca.cert)
	previous.cert.NotAfter = time.Now().Add(-time.Minute)
	der, err := x509.CreateCertificate(rand.Reader, previous.cert, previous.cert, &previous.key.PublicKey, previous.key)
	if err != nil {
		t.Fatal(err)
	}
	ca.pem = append(ca.pem, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	endpoint, service := tlsEnrollmentServer(t, ca, false, false)
	dir := t.TempDir()
	path, provisioned := filepath.Join(dir, "state.json"), filepath.Join(dir, "bootstrap.pem")
	if err := os.WriteFile(provisioned, ca.pem, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := openAgentConnection(ctx, endpoint, path, "test-enrollment-token", provisioned, false)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := refreshIdentity(ctx, endpoint, path); err != nil {
		t.Fatal(err)
	}
	cf := certPathsFor(path)
	cfg, err := loadMTLSConfig(cf)
	if err != nil || !cfg.RootCAs.Equal(current) {
		t.Fatal("expired root remains trusted", err)
	}
	bundle, err := os.ReadFile(cf.CA)
	if err != nil || !bytes.Equal(bundle, ca.pem) || service.trusted.Load() != 9 {
		t.Fatal("transition bundle was not acknowledged verbatim", err)
	}
}

func TestBootstrapTLSVerification(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		wrongCA, wrongName, expired bool
	}{
		{name: "trusted"}, {name: "wrong-ca", wrongCA: true}, {name: "wrong-name", wrongName: true}, {name: "expired", expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ca := newTestCA(t)
			endpoint, service := tlsEnrollmentServer(t, ca, tc.expired, tc.wrongName)
			root := t.TempDir()
			caPath := filepath.Join(root, "trusted-ca.pem")
			state := filepath.Join(root, "state.json")
			trusted := ca.pem
			if tc.wrongCA {
				trusted = newTestCA(t).pem
			}
			if err := os.WriteFile(caPath, trusted, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			conn, err := openAgentConnection(ctx, endpoint, state, "test-enrollment-token", caPath, false)
			if tc.wrongCA || tc.wrongName || tc.expired {
				if err == nil {
					conn.Close()
					t.Fatal("untrusted registration accepted")
				}
				if service.calls.Load() != 0 {
					t.Fatal("enrollment token reached untrusted server")
				}
				if _, err := os.Stat(state); !os.IsNotExist(err) {
					t.Fatal("failed TLS wrote identity")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			verifyMTLS := func() {
				stream, err := agentv1.NewAgentChannelClient(conn).Connect(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := stream.Send(helloMessage(&agentState{AgentID: "test-agent"}, 1)); err != nil {
					t.Fatal(err)
				}
				reply, err := stream.Recv()
				if err != nil || reply.GetServerHello().GetServerVersion() != "mtls-confirmed" {
					t.Fatal("mTLS not verified", err)
				}
			}
			verifyMTLS()
			conn.Close()
			original, err := os.ReadFile(state)
			if err != nil {
				t.Fatal(err)
			}
			conn, err = openAgentConnection(ctx, endpoint, state, "must-not-enroll-again", "", false)
			if err != nil {
				t.Fatal(err)
			}
			verifyMTLS()
			conn.Close()
			current, _ := os.ReadFile(state)
			if string(original) != string(current) || service.calls.Load() != 1 {
				t.Fatal("restart changed identity or enrolled again")
			}
			if err := os.Remove(certPathsFor(state).Key); err != nil {
				t.Fatal(err)
			}
			if conn, err := openAgentConnection(ctx, endpoint, state, "must-not-recover-by-enrolling", caPath, false); err == nil {
				conn.Close()
				t.Fatal("partial identity accepted")
			}
			if conn, err := openAgentConnection(ctx, endpoint, state, "test", caPath, true); err == nil {
				conn.Close()
				t.Fatal("partial TLS identity downgraded to plaintext")
			}
			if service.calls.Load() != 1 {
				t.Fatal("partial identity reenrolled")
			}
		})
	}
}
func TestBootstrapRequiresTrustedCA(t *testing.T) {
	if _, err := bootstrapCredentials(""); err == nil {
		t.Fatal("missing CA accepted")
	}
	p := filepath.Join(t.TempDir(), "bad.pem")
	os.WriteFile(p, []byte("not a certificate"), 0600)
	if _, err := bootstrapCredentials(p); err == nil {
		t.Fatal("malformed CA accepted")
	}
	if conn, err := openAgentConnection(context.Background(), "127.0.0.1:1", filepath.Join(t.TempDir(), "state.json"), "test", p, true); err == nil {
		conn.Close()
		t.Fatal("plaintext enrollment accepted")
	}
}

func TestBootstrapRejectsNonCAAndMixedPEM(t *testing.T) {
	ca := newTestCA(t)
	leaf, key := ca.leaf(t, false, false, false)
	for _, tc := range []struct {
		name string
		pem  []byte
	}{
		{"leaf as root", leaf},
		{"key appended to valid CA", append(append([]byte(nil), ca.pem...), key...)},
		{"text appended to valid CA", append(append([]byte(nil), ca.pem...), []byte("junk")...)},
		{"malformed block before valid CA", append([]byte("-----BEGIN CERTIFICATE-----\ninvalid\n-----END CERTIFICATE-----\n"), ca.pem...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "ca.pem")
			if err := os.WriteFile(p, tc.pem, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := bootstrapCredentials(p); err == nil {
				t.Fatal("invalid bootstrap CA bundle was accepted")
			}
		})
	}
}

func TestBootstrapRejectsIncompleteResponse(t *testing.T) {
	ca := newTestCA(t)
	endpoint, service := tlsEnrollmentServer(t, ca, false, false)
	service.response.ClientCertPem = "invalid"
	root := t.TempDir()
	caPath := filepath.Join(root, "trusted.pem")
	if err := os.WriteFile(caPath, ca.pem, 0600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state.json")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if conn, err := openAgentConnection(ctx, endpoint, state, "test", caPath, false); err == nil {
		conn.Close()
		t.Fatal("incomplete enrollment response accepted")
	}
	for _, filename := range []string{state, certPathsFor(state).Cert, certPathsFor(state).Key, certPathsFor(state).CA} {
		if _, err := os.Stat(filename); !os.IsNotExist(err) {
			t.Fatal("invalid response wrote identity")
		}
	}
}
