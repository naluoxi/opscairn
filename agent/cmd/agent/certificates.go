package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/naluoxi/opscairn/proto/paneltrust"
	"google.golang.org/grpc/credentials"
)

// New handshakes reload the identity and trust bundle. Existing streams keep
// their connection; TLS verification remains in the standard gRPC credentials.
type reloadingCredentials struct{ files certFiles }

func (c *reloadingCredentials) ClientHandshake(ctx context.Context, authority string, connection net.Conn) (net.Conn, credentials.AuthInfo, error) {
	config, err := loadMTLSConfig(c.files)
	if err != nil {
		return nil, nil, err
	}
	return credentials.NewTLS(config).ClientHandshake(ctx, authority, connection)
}

func (c *reloadingCredentials) ServerHandshake(net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return nil, nil, errors.New("Agent 凭据仅用于客户端")
}

func (c *reloadingCredentials) Info() credentials.ProtocolInfo {
	return credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12}).Info()
}

func (c *reloadingCredentials) Clone() credentials.TransportCredentials {
	return &reloadingCredentials{files: c.files}
}

func (c *reloadingCredentials) OverrideServerName(string) error {
	return errors.New("Agent 不允许覆盖接入地址的 TLS 名称")
}

func loadMTLSConfig(cf certFiles) (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(cf.Cert, cf.Key)
	if err != nil {
		return nil, errors.New("cannot read the client certificate or private key")
	}
	caPEM, err := os.ReadFile(cf.CA)
	if err != nil {
		return nil, errors.New("cannot read the CA certificate")
	}
	pool, err := paneltrust.Roots(caPEM, time.Now())
	if err != nil {
		return nil, errors.New("cannot parse the CA certificate")
	}
	return &tls.Config{Certificates: []tls.Certificate{certificate}, RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// The key is unchanged, so one atomic certificate replacement cannot leave a
// new-certificate/old-key mismatch. The caller keeps the old identity on error.
func saveRenewedCertificate(cf certFiles, agentID string, certificate []byte) error {
	ca, err := os.ReadFile(cf.CA)
	if err != nil {
		return errors.New("无法读取可信 CA")
	}
	if err := validateRenewedCertificate(cf, agentID, certificate, ca); err != nil {
		return err
	}
	return atomicIdentityFile(cf.Cert, certificate)
}

func validateRenewedCertificate(cf certFiles, agentID string, certificate, ca []byte) error {
	key, err := os.ReadFile(cf.Key)
	if err != nil {
		return errors.New("无法读取现有客户端私钥")
	}
	pair, err := tls.X509KeyPair(certificate, key)
	if err != nil || len(pair.Certificate) == 0 {
		return errors.New("续签证书与现有私钥不匹配")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.Subject.CommonName != agentID {
		return errors.New("续签证书身份不匹配")
	}
	roots, err := paneltrust.Roots(ca, time.Now())
	if err != nil {
		return errors.New("可信 CA 无效")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: time.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return errors.New("续签证书链或有效期无效")
	}
	return nil
}

func atomicIdentityFile(path string, content []byte) error {
	directory := filepath.Dir(path)
	file, err := os.CreateTemp(directory, ".opscairn-identity-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	defer file.Close()
	if _, err := file.Write(content); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return replaceIdentityFile(name, path)
}
