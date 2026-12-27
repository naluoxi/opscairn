package sshaccess

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"strconv"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

type PublicKey struct {
	CredentialID idgen.ID `json:"credential_id"`
	Name         string   `json:"name"`
	Username     string   `json:"username"`
	Algorithm    string   `json:"algorithm"`
	Key          string   `json:"public_key"`
	Fingerprint  string   `json:"fingerprint"`
}

func describeKey(v CredentialView, pub ssh.PublicKey) PublicKey {
	alg := pub.Type()
	if p, ok := pub.(ssh.CryptoPublicKey); ok {
		switch key := p.CryptoPublicKey().(type) {
		case ed25519.PublicKey:
			alg = "ed25519"
		case *rsa.PublicKey:
			alg = "rsa" + strconv.Itoa(key.N.BitLen())
		}
	}
	return PublicKey{CredentialID: v.ID, Name: v.Name, Username: v.Username, Algorithm: alg, Key: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), Fingerprint: ssh.FingerprintSHA256(pub)}
}

// GenerateSSHKey never exports the private half to the caller. The existing
// credential vault encrypts the new key, with no additional user passphrase.
func (s *Service) GenerateSSHKey(ctx context.Context, actor *auth.User, name, username, algorithm string, check func(context.Context, *sql.Tx) error) (PublicKey, error) {
	if _, err := s.credentialAdmin(ctx, actor); err != nil {
		return PublicKey{}, err
	}
	if check == nil {
		return PublicKey{}, ErrDenied
	}
	if s.vault == nil {
		return PublicKey{}, credential.ErrUnavailable
	}
	var key crypto.Signer
	var err error
	switch algorithm {
	case "", "ed25519":
		_, key, err = ed25519.GenerateKey(rand.Reader)
	case "rsa4096":
		key, err = rsa.GenerateKey(rand.Reader, 4096)
	default:
		return PublicKey{}, ErrInvalid
	}
	if err != nil {
		return PublicKey{}, err
	}
	pub, err := ssh.NewPublicKey(key.Public())
	if err != nil {
		return PublicKey{}, err
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		return PublicKey{}, err
	}
	defer clear(block.Bytes)
	encoded := pem.EncodeToMemory(block)
	defer clear(encoded)
	v, err := s.createCredential(ctx, actor, CredentialInput{Name: name, Username: username, Kind: "ssh_private_key", PrivateKey: string(encoded)}, check)
	if v == nil {
		return PublicKey{}, err
	}
	return describeKey(*v, pub), err
}

// CredentialPublicKey also supports previously imported, passphrase-protected
// private keys. Do not return the original key comment or a parsing error.
func (s *Service) CredentialPublicKey(ctx context.Context, actor *auth.User, id idgen.ID) (PublicKey, error) {
	if _, err := s.credentialAdmin(ctx, actor); err != nil {
		return PublicKey{}, err
	}
	if s.vault == nil {
		return PublicKey{}, credential.ErrUnavailable
	}
	v := CredentialView{ID: id}
	var encrypted []byte
	if err := s.db.QueryRowContext(ctx, `SELECT name,username,ciphertext FROM credentials
 WHERE id=$1 AND shared AND kind='ssh_private_key'`, id).Scan(&v.Name, &v.Username, &encrypted); err != nil {
		return PublicKey{}, ErrNotFound
	}
	plain, err := s.vault.Open(strconv.FormatInt(int64(id), 10), encrypted)
	if err != nil {
		return PublicKey{}, credential.ErrUnavailable
	}
	defer clear(plain)
	var secret secretData
	if json.Unmarshal(plain, &secret) != nil {
		return PublicKey{}, ErrInvalid
	}
	signer, err := secret.signer()
	if err != nil {
		return PublicKey{}, ErrInvalid
	}
	return describeKey(v, signer.PublicKey()), nil
}
