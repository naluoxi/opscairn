// Package pki 管理控制端 CA 与证书签发，是 mTLS 传输的信任根。
//
// Phase 1 选型验证范围（D028 / D040）：
//   - CA 首次启动时生成（ECDSA P-256）并入库，之后复用；
//   - 注册成功即签发客户端证书，CN = agent_id —— 运行凭据的证书形式；
//   - 服务器证书每次启动按配置 SAN 重新签发（CA 不变，客户端验证不受
//     影响）；CA 切签后新握手读取当前签发 CA。
//
// 吊销策略（v1 实验）：agents.revoked_at 一票否决，不实现 CRL/OCSP，
// 公共签发信息进入审计，续签公共证书用于幂等回复，不实现通用 PKI。
package pki

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"
)

// caID 是历史首个 CA 的行号；后续在役引用由生命周期表维护。
const caID = 1

const (
	caValidity       = 10 * 365 * 24 * time.Hour
	serverValidity   = 365 * 24 * time.Hour
	clientValidity   = 365 * 24 * time.Hour
	serverCommonName = "opscairn-controlplane"
)

// CA 是在役证书颁发机构。
type CA struct {
	Cert    *x509.Certificate
	Key     *ecdsa.PrivateKey
	certPEM string
	keyPEM  string
}

// CertPool 返回只含本 CA 的校验池，供服务端验证客户端证书。
func (c *CA) CertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(c.Cert)
	return pool
}

// CACertPEM 返回 CA 证书 PEM，随注册响应下发给 Agent。
func (c *CA) CACertPEM() string { return c.certPEM }

// LoadOrCreateCA 读取在役 CA；不存在则生成并入库。
// 并发启动时以唯一主键兜底：插入冲突方重新读取。
func LoadOrCreateCA(ctx context.Context, db *sql.DB) (*CA, error) {
	var active sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT active_ca_id FROM certificate_authority_lifecycle WHERE singleton").Scan(&active); err != nil {
		return nil, fmt.Errorf("read the CA lifecycle state: %w", err)
	}
	id := int64(caID)
	if active.Valid {
		id = active.Int64
	}
	var certPEM, keyPEM string
	err := db.QueryRowContext(ctx,
		"SELECT cert_pem, key_pem FROM certificate_authorities WHERE id = $1 AND revoked_at IS NULL",
		id).Scan(&certPEM, &keyPEM)
	switch {
	case err == nil:
		if !active.Valid {
			if _, err := db.ExecContext(ctx, "UPDATE certificate_authority_lifecycle SET active_ca_id=$1 WHERE singleton AND active_ca_id IS NULL", caID); err != nil {
				return nil, err
			}
		}
		return parseCA(certPEM, keyPEM)
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("read the CA: %w", err)
	}
	if active.Valid {
		return nil, errors.New("active CA material is missing; restore the original backup")
	}

	ca, err := generateCA()
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO certificate_authorities (id, cert_pem, key_pem) VALUES ($1, $2, $3)
ON CONFLICT (id) DO NOTHING`, caID, ca.certPEM, ca.keyPEM); err != nil {
		return nil, fmt.Errorf("save the CA: %w", err)
	}
	// 并发启动时以数据库为准：重新读取在役行，避免用本地新生成的那把。
	err = db.QueryRowContext(ctx,
		"SELECT cert_pem, key_pem FROM certificate_authorities WHERE id = $1 AND revoked_at IS NULL",
		caID).Scan(&certPEM, &keyPEM)
	if err != nil {
		return nil, fmt.Errorf("reload the CA: %w", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE certificate_authority_lifecycle SET active_ca_id=$1 WHERE singleton AND active_ca_id IS NULL", caID); err != nil {
		return nil, err
	}
	return parseCA(certPEM, keyPEM)
}

// IssueServerCert 签发服务器证书：CN 固定，SAN 由调用方按接入地址配置。
func (c *CA) IssueServerCert(sans []string) (tls.Certificate, error) {
	now := time.Now()
	if c == nil || now.Before(c.Cert.NotBefore) || !now.Before(c.Cert.NotAfter) {
		return tls.Certificate{}, errors.New("在役 CA 尚未生效或已到期")
	}
	notAfter := now.Add(serverValidity)
	if notAfter.After(c.Cert.NotAfter) {
		notAfter = c.Cert.NotAfter
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("生成服务器密钥失败: %w", err)
	}
	template := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: serverCommonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	applySANs(template, sans)

	certDER, err := x509.CreateCertificate(rand.Reader, template, c.Cert, &key.PublicKey, c.Key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("签发服务器证书失败: %w", err)
	}
	return tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encodeECKey(key)}),
	)
}

// IssueClientCert 签发客户端证书，CN = agentID（mTLS 身份载体）。
// 返回 PEM 文本，由 Agent 落盘使用。
func (c *CA) IssueClientCert(agentID string) (certPEM, keyPEM string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("生成客户端密钥失败: %w", err)
	}
	certPEM, err = c.IssueClientCertForKey(agentID, &key.PublicKey, time.Now())
	if err != nil {
		return "", "", err
	}
	keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encodeECKey(key)}))
	return certPEM, keyPEM, nil
}

// IssueClientCertForKey signs an already-authorized identity and public key.
// The enrollment service owns authentication, renewal admission and auditing.
// No private key is generated or returned on this path.
func (c *CA) IssueClientCertForKey(agentID string, publicKey any, now time.Time) (string, error) {
	if c == nil || c.Cert == nil || c.Key == nil || agentID == "" || now.Before(c.Cert.NotBefore) || !now.Before(c.Cert.NotAfter) {
		return "", errors.New("证书签发机构不可用或已到期")
	}
	notAfter := now.Add(clientValidity)
	if notAfter.After(c.Cert.NotAfter) {
		notAfter = c.Cert.NotAfter
	}
	template := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: agentID},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, c.Cert, publicKey, c.Key)
	if err != nil {
		return "", fmt.Errorf("签发客户端证书失败: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})), nil
}

func generateCA() (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("生成 CA 密钥失败: %w", err)
	}
	template := &x509.Certificate{
		SerialNumber:          randomSerial(),
		Subject:               pkix.Name{CommonName: "opscairn-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("签发 CA 证书失败: %w", err)
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("解析 CA 证书失败: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("序列化 CA 私钥失败: %w", err)
	}
	return &CA{
		Cert:    cert,
		Key:     key,
		certPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})),
		keyPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})),
	}, nil
}

func parseCA(certPEM, keyPEM string) (*CA, error) {
	certBlock, _ := pem.Decode([]byte(certPEM))
	if certBlock == nil {
		return nil, errors.New("CA 证书 PEM 解析失败")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析 CA 证书失败: %w", err)
	}
	keyBlock, _ := pem.Decode([]byte(keyPEM))
	if keyBlock == nil {
		return nil, errors.New("CA 私钥 PEM 解析失败")
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析 CA 私钥失败: %w", err)
	}
	return &CA{Cert: cert, Key: key, certPEM: certPEM, keyPEM: keyPEM}, nil
}

// applySANs 把配置的 SAN 列表按 IP / 域名分别填入。
// 解析不成 IP 的一律按 DNS 名处理（含 localhost）。
func applySANs(template *x509.Certificate, sans []string) {
	for _, san := range sans {
		if san == "" {
			continue
		}
		if ip := net.ParseIP(san); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
			continue
		}
		template.DNSNames = append(template.DNSNames, san)
	}
}

func randomSerial() *big.Int {
	// 128 位随机序列号：x509 要求正数且唯一，随机碰撞概率可忽略。
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		panic("crypto/rand 不可用: " + err.Error())
	}
	return n.Add(n, big.NewInt(1))
}

func encodeECKey(key *ecdsa.PrivateKey) []byte {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		panic("序列化私钥失败: " + err.Error())
	}
	return der
}
