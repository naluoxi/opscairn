// Package credential 加密独立凭据；主密钥只由部署环境注入，不入数据库。
package credential

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
)

var ErrUnavailable = errors.New("未配置凭据主密钥")

// Vault 使用 AES-256-GCM；每次写入使用独立随机 nonce，AAD 绑定凭据 ID。
type Vault struct {
	aead cipher.AEAD
}

func New(encodedKey string) (*Vault, error) {
	if encodedKey == "" {
		return nil, ErrUnavailable
	}
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil || len(key) != 32 {
		return nil, errors.New("CREDENTIALS_MASTER_KEY must be a Base64-encoded 32-byte random key")
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("could not initialize credential encryption")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errors.New("could not initialize credential encryption")
	}
	return &Vault{aead: aead}, nil
}

func (v *Vault) Seal(id string, plain []byte) []byte {
	nonce := make([]byte, v.aead.NonceSize())
	_, _ = rand.Read(nonce)
	// 首字节是格式版本；版本改变时不能将旧密文按新格式解密。
	out := append([]byte{1}, nonce...)
	return v.aead.Seal(out, nonce, plain, []byte("opscairn:credential:"+id))
}

func (v *Vault) Open(id string, encrypted []byte) ([]byte, error) {
	n := v.aead.NonceSize()
	if len(encrypted) < 1+n+v.aead.Overhead() || encrypted[0] != 1 {
		return nil, errors.New("凭据密文格式无效")
	}
	plain, err := v.aead.Open(nil, encrypted[1:1+n], encrypted[1+n:], []byte("opscairn:credential:"+id))
	if err != nil {
		return nil, errors.New("凭据无法解密，请检查主密钥或密文完整性")
	}
	return plain, nil
}
