package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/proto/paneltrust"
	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var errCertificateReplaced = errors.New("connector certificate replaced")

// The trust receipt shares the atomic file with the exact bundle and leaf.
// Old installations have no receipt and start with revision zero.
type savedIdentity struct {
	workspace.Identity
	Revision         int64 `json:"trust_revision,omitempty"`
	ScopedWorkspaces bool  `json:"scoped_workspaces,omitempty"`
}

type localIdentity struct {
	path   string
	keyPEM []byte
	savedIdentity
	transport *tls.Config
}

// Only an existing, unscoped identity with the same CN may keep using
// the original journal. Its previous certificate can have expired.
func (id *localIdentity) reuseLegacyJournal(previous []byte) bool {
	var old savedIdentity
	if json.Unmarshal(previous, &old) != nil || old.ScopedWorkspaces {
		return false
	}
	block, _ := pem.Decode([]byte(old.Certificate))
	if block == nil || block.Type != "CERTIFICATE" {
		return false
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	return err == nil && leaf.Subject.CommonName == id.transport.Certificates[0].Leaf.Subject.CommonName
}

func (id *localIdentity) workspaceDir() string {
	dir := filepath.Dir(id.path)
	if !id.ScopedWorkspaces {
		return dir
	}
	name := id.transport.Certificates[0].Leaf.Subject.CommonName
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(dir, "workspaces-"+hex.EncodeToString(sum[:]))
}

func (id *localIdentity) install(next savedIdentity, persist bool) error {
	if len(next.Certificate) > 16<<10 || next.Revision < id.Revision ||
		(id.Revision != 0 && id.Revision == next.Revision && id.TrustBundle != next.TrustBundle) {
		return errors.New("invalid sandbox trust update")
	}
	roots, err := paneltrust.Roots([]byte(next.TrustBundle), time.Now())
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair([]byte(next.Certificate), id.keyPEM)
	if err != nil {
		return errors.New("client certificate does not match local key")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !strings.HasPrefix(leaf.Subject.CommonName, workspace.IdentityPrefix) ||
		(id.transport != nil && leaf.Subject.CommonName != id.transport.Certificates[0].Leaf.Subject.CommonName) {
		return errors.New("invalid sandbox certificate")
	}
	pair.Leaf = leaf
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return errors.New("sandbox certificate not valid, renew enrollment")
	}
	if persist {
		if err := next.save(id.path); err != nil {
			return err
		}
	}
	id.savedIdentity = next
	id.transport = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, RootCAs: roots, ServerName: workspace.ServerName}
	return nil
}

func (state savedIdentity) save(path string) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".identity-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(state)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// Only the maintenance goroutine changes id. The stream owns an immutable
// credential snapshot until all current operations have completed.
func (id *localIdentity) maintain(ctx context.Context, client pb.SandboxChannelClient, renewed chan<- struct{}) {
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		reply, err := client.RenewCertificate(call, &pb.RenewCertificateRequest{TrustedRevision: id.Revision})
		cancel()
		if status.Code(err) == codes.Unimplemented {
			return // A pre-renewal Panel can still serve the existing stream.
		}
		if err == nil && reply.GetTrustRevision() < 1 {
			err = errors.New("invalid trust revision")
		}
		if err == nil {
			next := id.savedIdentity
			next.TrustBundle, next.Revision = reply.GetCaBundlePem(), reply.GetTrustRevision()
			if cert := reply.GetClientCertPem(); cert != "" {
				next.Certificate = cert
			}
			if next != id.savedIdentity {
				replaced := next.Certificate != id.Certificate
				if err = id.install(next, true); err == nil {
					if replaced {
						close(renewed)
						return
					}
					continue // acknowledge only after durable storage
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			log.Print("Certificate maintenance failed. Keeping current identity and retrying.")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}
