package credential

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestVaultIntegrityAndBinding(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	v, err := New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("test-private-credential")
	ciphertext := v.Seal("1", plain)
	if bytes.Contains(ciphertext, plain) || bytes.Equal(ciphertext, v.Seal("1", plain)) {
		t.Fatal("明文泄露或 nonce 重复")
	}
	opened, err := v.Open("1", ciphertext)
	if err != nil || !bytes.Equal(opened, plain) {
		t.Fatal("正确主密钥无法解密")
	}
	if _, err := v.Open("2", ciphertext); err == nil {
		t.Fatal("密文被移植到其他凭据后仍可解密")
	}
	ciphertext[len(ciphertext)-1] ^= 1
	if _, err := v.Open("1", ciphertext); err == nil {
		t.Fatal("篡改未被检测")
	}
	for _, input := range []string{"", "invalid", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := New(input); err == nil {
			t.Fatal("接受了无效密钥")
		}
	}
	_, _ = rand.Read(key)
	other, _ := New(base64.StdEncoding.EncodeToString(key))
	if _, err := other.Open("1", v.Seal("1", plain)); err == nil {
		t.Fatal("错误主密钥仍可解密")
	}
}
