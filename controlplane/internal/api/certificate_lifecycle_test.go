package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func TestCertificateRenewalAndCARotationTLS(t *testing.T) {
	db := terminalTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ids, _ := idgen.New(981)
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "certificate-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	enroll := enrollment.NewService(db, time.Hour, ca, ids)
	_, token, _, err := enroll.AddHost(ctx, "证书验证资产")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := enroll.Enroll(ctx, token, enrollment.EnrollReported{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair([]byte(identity.ClientCert), []byte(identity.ClientKey))
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	shortDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(900), Subject: pkix.Name{CommonName: identity.Agent.ID}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, ca.Cert, leaf.PublicKey, ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	shortPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: shortDER}))
	manager := enroll.Authorities()
	otherPanel := pki.NewAuthorityManager(db, audit)
	checkPublicBundle := func(want int) {
		t.Helper()
		bundle, err := manager.EnrollmentPublicBundle(ctx)
		if err != nil {
			t.Fatal(err)
		}
		peerBundle, err := otherPanel.EnrollmentPublicBundle(ctx)
		if err != nil || !bytes.Equal(bundle, peerBundle) {
			t.Fatal("Panels disagree on canonical public CA bytes", err)
		}
		count := 0
		for len(bundle) != 0 {
			block, rest := pem.Decode(bundle)
			if block == nil || block.Type != "CERTIFICATE" || !bytes.Equal(bundle[:len(bundle)-len(rest)], pem.EncodeToMemory(block)) {
				t.Fatal("public bundle contained data other than canonical certificate PEM")
			}
			certificate, err := x509.ParseCertificate(block.Bytes)
			if err != nil || !certificate.IsCA {
				t.Fatal("public bundle contained a non-CA certificate", err)
			}
			count++
			bundle = rest
		}
		if count != want {
			t.Fatalf("public bundle contained %d roots, want %d", count, want)
		}
	}
	checkPublicBundle(1)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2"}, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return otherPanel.ServerTLSConfig(ctx, []string{"127.0.0.1"})
	}})))
	agentv1.RegisterAgentChannelServer(server, agentapi.NewServer(enroll, inventory.NewStore(db, ids), agentapi.NewHub()))
	go server.Serve(listener)
	defer server.Stop()
	client := func(bundle, certificate string) agentv1.AgentChannelClient {
		t.Helper()
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM([]byte(bundle))
		config := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		if certificate != "" {
			pair, err := tls.X509KeyPair([]byte(certificate), []byte(identity.ClientKey))
			if err != nil {
				t.Fatal(err)
			}
			config.Certificates = []tls.Certificate{pair}
		}
		connection, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(config)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { connection.Close() })
		return agentv1.NewAgentChannelClient(connection)
	}
	call := func(client agentv1.AgentChannelClient, revision idgen.Long) *agentv1.RenewCertificateResponse {
		t.Helper()
		response, err := client.RenewCertificate(ctx, &agentv1.RenewCertificateRequest{TrustedRevision: int64(revision)})
		if err != nil {
			t.Fatal("authenticated renewal failed", err)
		}
		return response
	}
	if _, err := client(identity.CACert, "").RenewCertificate(ctx, &agentv1.RenewCertificateRequest{}); err == nil {
		t.Fatal("anonymous TLS renewed a certificate")
	}
	oldClient := client(identity.CACert, shortPEM)
	// Losing the first response must not produce another issuance on retry.
	first := call(oldClient, 0)
	var group sync.WaitGroup
	failures := make(chan error, 6)
	for i := 0; i < 6; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			response, err := oldClient.RenewCertificate(ctx, &agentv1.RenewCertificateRequest{})
			if err != nil {
				failures <- err
				return
			}
			if response.GetClientCertPem() != first.GetClientCertPem() {
				failures <- errors.New("concurrent renewal returned a different certificate")
			}
		}()
	}
	group.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM agent_certificate_renewals").Scan(&count); err != nil || count != 1 {
		t.Fatalf("renewal retry issued %d certificates: %v", count, err)
	}
	if first.GetClientCertPem() == "" {
		t.Fatal("certificate inside renewal window was not renewed")
	}
	currentClient := client(first.GetCaBundlePem(), first.GetClientCertPem())
	call(currentClient, idgen.Long(first.GetTrustRevision()))
	state, err := manager.Status(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Advance(ctx, admin, "prepare", state.Revision); err != nil {
		t.Fatal(err)
	}
	checkPublicBundle(2)
	state, err = otherPanel.Status(ctx, admin)
	if err != nil || state.Phase != "preparing" {
		t.Fatal("another panel did not observe preparation", err)
	}
	if err := otherPanel.Advance(ctx, admin, "cutover", state.Revision); !errors.Is(err, pki.ErrLifecycleConflict) {
		t.Fatal("offline/unacknowledged agent did not block cutover", err)
	}
	prepared := call(currentClient, 0)
	dualClient := client(prepared.GetCaBundlePem(), first.GetClientCertPem())
	call(dualClient, idgen.Long(prepared.GetTrustRevision()))
	if err := otherPanel.Advance(ctx, admin, "cutover", state.Revision); err != nil {
		t.Fatal(err)
	}
	state, err = manager.Status(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Advance(ctx, admin, "retire", state.Revision); !errors.Is(err, pki.ErrLifecycleConflict) {
		t.Fatal("old client certificate did not block retirement", err)
	}
	rotated := call(dualClient, idgen.Long(prepared.GetTrustRevision()))
	if rotated.GetClientCertPem() == "" {
		t.Fatal("CA cutover did not trigger renewal outside time window")
	}
	newClient := client(rotated.GetCaBundlePem(), rotated.GetClientCertPem())
	call(newClient, idgen.Long(rotated.GetTrustRevision()))
	if err := manager.Advance(ctx, admin, "retire", state.Revision); err != nil {
		t.Fatal(err)
	}
	checkPublicBundle(1)
	state, err = manager.Status(ctx, admin)
	if err != nil || state.Phase != "retiring" {
		t.Fatal("retirement distribution phase missing", err)
	}
	if err := manager.Advance(ctx, admin, "finalize", state.Revision); !errors.Is(err, pki.ErrLifecycleConflict) {
		t.Fatal("removed-root acknowledgement was not required", err)
	}
	newOnly := call(newClient, 0)
	newOnlyClient := client(newOnly.GetCaBundlePem(), rotated.GetClientCertPem())
	call(newOnlyClient, idgen.Long(newOnly.GetTrustRevision()))
	if err := otherPanel.Advance(ctx, admin, "finalize", state.Revision); err != nil {
		t.Fatal(err)
	}
	call(newOnlyClient, 0)
	failedCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	_, err = client(newOnly.GetCaBundlePem(), shortPEM).RenewCertificate(failedCtx, &agentv1.RenewCertificateRequest{})
	stop()
	if err == nil {
		t.Fatal("retired CA still authenticated a new TLS connection")
	}
	if _, err := db.Exec("UPDATE agents SET revoked_at=now() WHERE id=$1", identity.Agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := newOnlyClient.RenewCertificate(ctx, &agentv1.RenewCertificateRequest{}); err == nil {
		t.Fatal("revoked identity renewed over an established TLS connection")
	}
	shortBlock, _ := pem.Decode([]byte(shortPEM))
	shortLeaf, _ := x509.ParseCertificate(shortBlock.Bytes)
	if _, err := manager.Renew(ctx, shortLeaf, 0, shortLeaf.NotAfter.Add(time.Second)); !errors.Is(err, pki.ErrRenewalIdentity) {
		t.Fatal("expired identity accepted after earlier authentication")
	}
	var auditJSON string
	if err := db.QueryRow("SELECT string_agg(detail::text,'') FROM audit_logs").Scan(&auditJSON); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditJSON, token) || strings.Contains(auditJSON, identity.ClientKey) || strings.Contains(auditJSON, identity.Credential) {
		t.Fatal("secret entered certificate audit")
	}
}
