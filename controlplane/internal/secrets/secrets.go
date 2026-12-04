// Package secrets 统一密钥材料的哈希与随机生成。
//
// 收敛到一处的理由：哈希算法与令牌格式是跨模块的安全契约
// （enrollment 的注册令牌/运行凭据、auth 的会话令牌共用），
// 分散实现会以「各自微调」的方式腐化。
package secrets

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"strings"
)

// Hash 计算 SHA-256 十六进制。用于高熵随机值的查找索引
// （令牌、凭据、会话）：输入本身不可预测，加盐没有收益，
// 与低熵口令的 bcrypt 是两套场景，勿混用。
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// RandomHex 生成 n 字节随机数的 hex 形式（2n 字符）。
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand 不可用: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// RandomBase32 生成 n 字节随机数的 base32 小写无填充形式。
// 只含 base32 字母，可安全进 shell 命令行（安装命令、初始密码）。
func RandomBase32(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand 不可用: " + err.Error())
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

// RandomPassword 生成 16 字节 base32 初始密码（约 26 字符）。
func RandomPassword() string {
	return RandomBase32(16)
}
