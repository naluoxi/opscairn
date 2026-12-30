package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"github.com/naluoxi/opscairn/sandbox/internal/runtime"
	"google.golang.org/grpc"
)

type renewalClient struct {
	pb.SandboxChannelClient
	grpc.ClientStream
	ctx      context.Context
	in       chan *pb.Control
	out      chan *pb.Event
	requests chan int64
	replies  chan *pb.RenewCertificateResponse
}

func (c *renewalClient) Connect(ctx context.Context, _ ...grpc.CallOption) (pb.SandboxChannel_ConnectClient, error) {
	c.ctx = ctx
	return c, nil
}

func (c *renewalClient) Send(ev *pb.Event) error {
	select {
	case c.out <- ev:
		return nil
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

func (c *renewalClient) Recv() (*pb.Control, error) {
	select {
	case msg := <-c.in:
		return msg, nil
	case <-c.ctx.Done():
		return nil, c.ctx.Err()
	}
}

func (c *renewalClient) RenewCertificate(ctx context.Context, req *pb.RenewCertificateRequest, _ ...grpc.CallOption) (*pb.RenewCertificateResponse, error) {
	select {
	case c.requests <- req.TrustedRevision:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case reply := <-c.replies:
		return reply, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type renewalWork struct{ started, release chan struct{} }

func (m *renewalWork) Configure(workspace.Config) error { return nil }
func (m *renewalWork) Track(workspace.Request) func()   { return func() {} }
func (m *renewalWork) Resources() workspace.Resources   { return workspace.Resources{Ready: true} }
func (m *renewalWork) Execute(ctx context.Context, _ workspace.Request, _ func(workspace.Output)) (workspace.Result, error) {
	close(m.started)
	select {
	case <-m.release:
		return workspace.Result{ExitCode: 42}, nil
	case <-ctx.Done():
		return workspace.Result{}, ctx.Err()
	}
}

func TestPersistedRenewalDrainsAndReconnects(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	ca, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test root"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	sign := func(cert *x509.Certificate, pub any) string {
		raw, err := x509.CreateCertificate(rand.Reader, cert, root, pub, ca)
		must(err)
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}))
	}
	bundle := sign(root, &ca.PublicKey)
	currentRoots := x509.NewCertPool()
	currentRoots.AppendCertsFromPEM([]byte(bundle))
	previousKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	previous := *root
	previous.Subject.CommonName = "previous root"
	previous.NotAfter = time.Now().Add(-time.Minute)
	expiredDER, err := x509.CreateCertificate(rand.Reader, &previous, &previous, &previousKey.PublicKey, previousKey)
	must(err)
	expired := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: expiredDER}))
	// A fresh enrollment during transition includes the expired previous
	// CA until every participant acknowledges this exact bundle.
	bundle += "\n" + expired
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "sandbox:fixture"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, NotBefore: root.NotBefore, NotAfter: time.Now().Add(time.Hour)}
	old := sign(leaf, &key.PublicKey)
	leaf.SerialNumber = big.NewInt(3)
	leaf.NotAfter = time.Now().Add(2 * time.Hour)
	fresh := sign(leaf, &key.PublicKey)
	raw, err := x509.MarshalECPrivateKey(key)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "client.key"), raw, 0600))
	initial, err := json.Marshal(workspace.Identity{Certificate: old, TrustBundle: bundle})
	must(err)
	must(os.WriteFile(filepath.Join(dir, "identity.json"), initial, 0600))
	load := func() *localIdentity {
		t.Helper()
		id, err := identity(ctx, config{StateDir: dir}, "")
		must(err)
		return id
	}
	id := load()
	if id.TrustBundle != bundle || !id.transport.RootCAs.Equal(currentRoots) {
		t.Fatal("must retain the original bundle but exclude the expired trust anchor")
	}
	staleDER, err := x509.CreateCertificate(rand.Reader, leaf, &previous, &key.PublicKey, previousKey)
	must(err)
	untrusted := id.savedIdentity
	untrusted.Certificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: staleDER}))
	if err := id.install(untrusted, false); err == nil {
		t.Fatal("accepted a valid leaf signed only by the expired root")
	}
	c := &renewalClient{in: make(chan *pb.Control, 4), out: make(chan *pb.Event, 8), requests: make(chan int64, 3), replies: make(chan *pb.RenewCertificateResponse, 3)}
	m := &renewalWork{make(chan struct{}), make(chan struct{})}
	done := make(chan error, 1)
	run := func(id *localIdentity) { done <- connect(ctx, c, m, filepath.Join(dir, "ready"), id) }
	event := func() *pb.Event {
		t.Helper()
		select {
		case msg := <-c.out:
			return msg
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return nil
	}
	request := func(want int64) {
		t.Helper()
		select {
		case rev := <-c.requests:
			if rev != want {
				t.Fatalf("receipt %d, want %d", rev, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	go run(id)
	if event().GetHello().GetProtocol() != workspace.Protocol {
		t.Fatal("missing hello")
	}
	request(0)
	c.replies <- &pb.RenewCertificateResponse{CaBundlePem: bundle, TrustRevision: 7}
	request(7)
	if persisted := load(); persisted.Revision != 7 || persisted.Certificate != old || persisted.TrustBundle != bundle {
		t.Fatal("receipt sent before durable write")
	}
	configData, _ := json.Marshal(workspace.DefaultConfig())
	c.in <- &pb.Control{Id: 1, Body: &pb.Control_ConfigureJson{ConfigureJson: configData}}
	if event().GetResourcesJson() == nil {
		t.Fatal("missing heartbeat")
	}
	c.in <- &pb.Control{Id: 2, Body: &pb.Control_RequestJson{RequestJson: []byte("{}")}}
	select {
	case <-m.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	c.replies <- &pb.RenewCertificateResponse{CaBundlePem: bundle, TrustRevision: 8, ClientCertPem: fresh}
	if !event().GetDrain() {
		t.Fatal("renewal did not pause admission")
	}
	close(m.release)
	var result workspace.Result
	must(json.Unmarshal(event().GetResultJson(), &result))
	if result.ExitCode != 42 {
		t.Fatal("renewal interrupted work")
	}
	c.in <- &pb.Control{Body: &pb.Control_Drained{Drained: true}}
	if err := <-done; !errors.Is(err, errCertificateReplaced) {
		t.Fatal("no reconnect", err)
	}
	persisted := load()
	if persisted.Revision != 8 || persisted.Certificate != fresh || persisted.transport.Certificates[0].Leaf.SerialNumber.Int64() != 3 || persisted.workspaceDir() != dir {
		t.Fatal("old identity reused")
	}
	next := persisted.savedIdentity
	next.TrustBundle = "invalid"
	if err := persisted.install(next, true); err == nil {
		t.Fatal("same revision accepted a different bundle")
	}
	next = persisted.savedIdentity
	next.Certificate = sign(leaf, &ca.PublicKey)
	if err := persisted.install(next, true); err == nil {
		t.Fatal("certificate with foreign key accepted")
	}
	persisted.path = filepath.Join(dir, "missing", "identity.json")
	next = persisted.savedIdentity
	next.Revision++
	if err := persisted.install(next, true); err == nil || persisted.Revision != 8 || load().Certificate != fresh {
		t.Fatal("failed write changed identity")
	}
}

func TestEnrollmentIsolatesWorkspaceJournals(t *testing.T) {
	ca, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture root"},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	certPEM := func(der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	der, err := x509.CreateCertificate(rand.Reader, root, root, &ca.PublicKey, ca)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in workspace.Enrollment
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Error("invalid enrollment")
			return
		}
		pub, err := x509.ParsePKIXPublicKey(in.PublicKey)
		if err != nil {
			t.Error(err)
			return
		}
		leaf := &x509.Certificate{
			SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: workspace.IdentityPrefix + in.Token},
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
			NotBefore: root.NotBefore, NotAfter: root.NotAfter,
		}
		cert, err := x509.CreateCertificate(rand.Reader, leaf, root, pub, ca)
		if err != nil {
			t.Error(err)
			return
		}
		json.NewEncoder(w).Encode(workspace.Identity{Certificate: certPEM(cert), TrustBundle: certPEM(der)})
	}))
	defer server.Close()
	for _, layout := range []string{"legacy", "scoped"} {
		t.Run(layout, func(t *testing.T) {
			cfg := config{Panel: server.URL, StateDir: t.TempDir()}
			load := func(token string) *localIdentity {
				t.Helper()
				id, err := identity(t.Context(), cfg, token)
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			open := func(id *localIdentity) *runtime.Manager {
				t.Helper()
				m, err := runtime.New(runtime.Config{Endpoint: server.URL, APIKey: "fixture", Image: "example:1"}, id.workspaceDir())
				if err != nil {
					t.Fatal(err)
				}
				return m
			}
			id := load("first")
			if filepath.Dir(id.workspaceDir()) != cfg.StateDir {
				t.Fatal("fresh enrollment used an unscoped directory")
			}
			if layout == "legacy" {
				if err := (savedIdentity{Identity: id.Identity}).save(id.path); err != nil {
					t.Fatal(err)
				}
				id = load("")
				if id.workspaceDir() != cfg.StateDir {
					t.Fatal("legacy directory changed on restart")
				}
			}
			oldDir := id.workspaceDir()
			open(id)
			journal := filepath.Join(oldDir, "workspaces.json")
			data, err := json.Marshal(map[string]any{
				"Config": workspace.DefaultConfig(),
				"Workspaces": map[string]any{strings.Repeat("a", 32): map[string]any{
					"Volume": strings.Repeat("b", 32), "GiB": 5, "LastUsed": time.Now(), "Prepared": true,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(journal, data, 0600); err != nil {
				t.Fatal(err)
			}
			for _, token := range []string{"", "first", ""} {
				same := load(token)
				if same.workspaceDir() != oldDir || open(same).Resources().ReservedGiB != 5 {
					t.Fatal("restart or re-enrollment lost existing volumes")
				}
			}
			replacement := load("other/../node")
			dir := replacement.workspaceDir()
			if dir == oldDir || filepath.Dir(dir) != cfg.StateDir || load("").workspaceDir() != dir {
				t.Fatal("replacement identity did not keep its own directory")
			}
			m := open(replacement)
			if m.Resources().Volumes != 0 || m.Resources().ReservedGiB != 0 {
				t.Fatal("replacement identity inherited old volumes")
			}
			if err := m.Configure(workspace.DefaultConfig()); err != nil {
				t.Fatal(err)
			}
			if after, err := os.ReadFile(journal); err != nil || string(after) != string(data) {
				t.Fatal("replacement identity modified the previous journal")
			}
		})
	}
}
