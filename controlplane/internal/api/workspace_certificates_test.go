package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/proto/paneltrust"
	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

func TestWorkspaceCertificateRotationTLS(t *testing.T) {
	db := terminalTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ids, _ := idgen.New(981)
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "connector-admin", "admin")
	must(err)
	ca, err := pki.LoadOrCreateCA(ctx, db)
	must(err)
	manager := pki.NewAuthorityManager(db, audit)
	node := sandboxapi.New(db, audit, manager, systemsettings.New(db, audit))
	state := func() pki.AuthorityStatus {
		t.Helper()
		s, err := manager.Status(ctx, admin)
		must(err)
		return s
	}
	if state().Workspace != nil {
		t.Fatal("unregistered Connector blocked rotation")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	must(err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	must(err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	enroll := func() workspace.Identity {
		t.Helper()
		token, _, err := node.Registration(ctx, admin)
		must(err)
		id, err := node.Enroll(ctx, workspace.Enrollment{Token: token, PublicKey: pub})
		must(err)
		return id
	}
	id := enroll()
	leaf, err := tls.X509KeyPair([]byte(id.Certificate), keyPEM)
	must(err)
	short := &x509.Certificate{
		Subject: pkix.Name{CommonName: leaf.Leaf.Subject.CommonName}, SerialNumber: big.NewInt(777),
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, short, ca.Cert, &key.PublicKey, ca.Key)
	must(err)
	shortLeaf, err := x509.ParseCertificate(der)
	must(err)
	if _, err := manager.RenewWorkspace(ctx, shortLeaf, 0, short.NotAfter); !errors.Is(err, pki.ErrRenewalIdentity) {
		t.Fatal("expired identity renewed", err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS12, NextProtos: []string{"h2"},
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return manager.ServerTLSConfig(ctx, []string{workspace.ServerName})
		},
	})))
	pb.RegisterSandboxChannelServer(server, node)
	go server.Serve(listener)
	defer server.Stop()
	dial := func(bundle, cert string, private []byte) pb.SandboxChannelClient {
		t.Helper()
		pool, err := paneltrust.Roots([]byte(bundle), time.Now())
		must(err)
		cfg := &tls.Config{RootCAs: pool, ServerName: workspace.ServerName, MinVersion: tls.VersionTLS12}
		if cert != "" {
			pair, err := tls.X509KeyPair([]byte(cert), private)
			must(err)
			cfg.Certificates = []tls.Certificate{pair}
		}
		cc, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
		must(err)
		t.Cleanup(func() { cc.Close() })
		return pb.NewSandboxChannelClient(cc)
	}
	if _, err := dial(id.TrustBundle, "", nil).RenewCertificate(ctx, &pb.RenewCertificateRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal("anonymous renewal was accepted", err)
	}
	call := func(c pb.SandboxChannelClient, revision int64) *pb.RenewCertificateResponse {
		t.Helper()
		res, err := c.RenewCertificate(ctx, &pb.RenewCertificateRequest{TrustedRevision: revision})
		must(err)
		return res
	}
	old := dial(id.TrustBundle, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), keyPEM)
	first := call(old, 0)
	if first.ClientCertPem == "" || call(old, 0).ClientCertPem != first.ClientCertPem {
		t.Fatal("renewal missed the expiry window or issued two different replies")
	}
	current := dial(first.CaBundlePem, first.ClientCertPem, keyPEM)
	if call(current, first.TrustRevision).ClientCertPem != "" {
		t.Fatal("valid leaf was unnecessarily renewed")
	}
	advance := func(action string, allowed bool) {
		t.Helper()
		err := manager.Advance(ctx, admin, action, state().Revision)
		if allowed {
			must(err)
		} else if !errors.Is(err, pki.ErrLifecycleConflict) {
			t.Fatal("rotation did not wait for Connector", action, err)
		}
	}
	advance("prepare", true)
	if roots := state().Authorities; len(roots) != 2 || roots[0].RoleCode != "active" || roots[1].RoleCode != "next" {
		t.Fatal("missing active or next CA role during preparation")
	}
	advance("cutover", false)
	// A live mTLS channel is online even before its first settings receipt.
	// A stale database timestamp alone must not make that channel skippable.
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	stream, err := current.Connect(streamCtx)
	must(err)
	must(stream.Send(&pb.Event{Body: &pb.Event_Hello{Hello: &pb.Hello{Version: "test", Protocol: workspace.Protocol}}}))
	_, err = stream.Recv()
	must(err)
	_, err = db.ExecContext(ctx, "UPDATE ai_workspace_node SET last_seen_at=now()-interval '2 minutes'")
	must(err)
	skip := &pki.WorkspaceSkip{Identity: leaf.Leaf.Subject.CommonName, Connected: node.Connected}
	if !node.Connected() || node.Available() {
		t.Fatal("expected a connected node with an unacknowledged configuration")
	}
	if err := manager.AdvanceWithWorkspace(ctx, admin, "cutover", state().Revision, skip); !errors.Is(err, pki.ErrLifecycleConflict) {
		t.Fatal("skipped a live Connector", err)
	}
	stopStream()
	dual := call(current, first.TrustRevision)
	advance("cutover", false)
	call(current, dual.TrustRevision)
	advance("cutover", true)
	if roots := state().Authorities; len(roots) != 2 || roots[0].RoleCode != "active" || roots[1].RoleCode != "previous" {
		t.Fatal("missing active or previous CA role after cutover")
	}
	rotated := call(current, dual.TrustRevision)
	if rotated.ClientCertPem == "" {
		t.Fatal("CA replacement did not renew the certificate")
	}
	call(current, rotated.TrustRevision)
	advance("retire", false)
	// A Connector returning after the previous root expired can no longer
	// renew its old leaf. Re-enroll its original key with a fresh token.
	expired := *ca.Cert
	expired.NotBefore = time.Now().Add(-24 * time.Hour)
	expired.NotAfter = time.Now().Add(-time.Hour)
	expiredDER, err := x509.CreateCertificate(rand.Reader, &expired, &expired, &ca.Key.PublicKey, ca.Key)
	must(err)
	expiredPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: expiredDER}))
	_, err = db.ExecContext(ctx, `UPDATE certificate_authorities SET cert_pem=$1
 WHERE id=(SELECT previous_ca_id FROM certificate_authority_lifecycle WHERE singleton)`, expiredPEM)
	must(err)
	if _, err := current.RenewCertificate(ctx, &pb.RenewCertificateRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal("expired root renewed a still-valid leaf", err)
	}
	restored := enroll()
	if !strings.Contains(restored.TrustBundle, expiredPEM) {
		t.Fatal("transition bundle unexpectedly dropped the previous root")
	}
	transport, err := manager.ServerTLSConfig(ctx, []string{workspace.ServerName})
	must(err)
	expected, err := paneltrust.Roots([]byte(restored.TrustBundle), time.Now())
	must(err)
	if !transport.ClientCAs.Equal(expected) {
		t.Fatal("server still trusts the expired root")
	}
	replacement := dial(restored.TrustBundle, restored.Certificate, keyPEM)
	unconfirmed := call(replacement, 0)
	if unconfirmed.CaBundlePem != restored.TrustBundle {
		t.Fatal("changed the bundle before acknowledgement")
	}
	advance("retire", false)
	call(replacement, rotated.TrustRevision)
	if s := state().Workspace; s == nil || s.NotAfter == nil || !s.Trusted || !s.CertificateUpdated {
		t.Fatalf("missing Connector progress: %+v", s)
	}
	advance("retire", true)
	newOnly := call(replacement, rotated.TrustRevision)
	advance("finalize", false)
	call(replacement, newOnly.TrustRevision)
	// A valid live stream must not be kicked while another Panel finalizes.
	restoredKey, err := tls.X509KeyPair([]byte(restored.Certificate), keyPEM)
	must(err)
	validation := make(chan error, 1)
	go func() {
		for i := 0; i < 12; i++ {
			if err := manager.ValidateClient(ctx, restoredKey.Leaf, time.Now()); err != nil {
				validation <- err
				return
			}
		}
		validation <- nil
	}()
	advance("finalize", true)
	must(<-validation)
	if _, err := current.RenewCertificate(ctx, &pb.RenewCertificateRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal("retired identity renewed on established stream", err)
	}
	call(dial(newOnly.CaBundlePem, rotated.ClientCertPem, keyPEM), newOnly.TrustRevision)
	manual := enroll()
	call(dial(manual.TrustBundle, manual.Certificate, keyPEM), 0)
	if _, err := db.ExecContext(ctx, "UPDATE ai_workspace_node SET key_hash=NULL WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	if _, err := replacement.RenewCertificate(ctx, &pb.RenewCertificateRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal("stale pinned key renewed over established stream", err)
	}
}
