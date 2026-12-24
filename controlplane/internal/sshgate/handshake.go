package sshgate

import (
	"bytes"
	"context"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

var errLogin = errors.New("SSH authentication failed")

// Each handshake owns its callbacks. No identity is committed on an
// unsigned public key query or shared between clients.
type identity struct {
	auth.SSHAccount
	login       Login
	method      string
	keyID       idgen.ID
	fingerprint string
	certificate certificateIdentity
}

func (s *Service) lookupKey(ctx context.Context, raw string, key ssh.PublicKey) (identity, error) {
	login, err := ParseLogin(raw)
	if err != nil {
		return identity{}, errLogin
	}
	if cert, ok := key.(*ssh.Certificate); ok {
		return s.lookupCertificate(ctx, raw, login, cert)
	}
	a := identity{login: login, method: "publickey", fingerprint: ssh.FingerprintSHA256(key)}
	var wire []byte
	err = s.db.QueryRowContext(ctx, `SELECT u.id,u.username,u.role,u.enabled,u.security_version,k.id,k.public_key
 FROM users u JOIN ssh_gateway_keys k ON k.user_id=u.id
 WHERE u.username=$1 AND u.enabled AND u.ssh_access_enabled AND u.removed_at IS NULL AND k.fingerprint=$2`, login.Username, a.fingerprint).
		Scan(&a.ID, &a.Username, &a.Role, &a.Enabled, &a.Version, &a.keyID, &wire)
	if err != nil || !bytes.Equal(wire, key.Marshal()) {
		return identity{}, errLogin
	}
	return a, nil
}

func challengeOne(challenge ssh.KeyboardInteractiveChallenge, prompt string) (string, error) {
	// OpenSSH prints the challenge name to stderr even for scripted clients.
	answers, err := challenge("", "", []string{prompt}, []bool{false})
	if err != nil || len(answers) != 1 {
		return "", errLogin
	}
	return answers[0], nil
}

func (s *Service) handshake(ctx context.Context, cfg Config, signer ssh.Signer, ip string, verified *identity) *ssh.ServerConfig {
	opts := &ssh.ServerConfig{MaxAuthTries: 5, ServerVersion: "SSH-2.0-OpsCairn",
		PublicKeyAuthAlgorithms: ssh.SupportedAlgorithms().PublicKeyAuths,
	}
	opts.AddHostKey(signer)
	finish := func(a identity) (*ssh.Permissions, error) {
		if a.ID <= 0 {
			return nil, errLogin
		}
		*verified = a
		return &ssh.Permissions{}, nil
	}
	if cfg.PublicKeyAuth {
		opts.PublicKeyCallback = func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if _, err := s.lookupKey(ctx, meta.User(), key); err != nil {
				return nil, errLogin
			}
			return &ssh.Permissions{}, nil
		}
		opts.VerifiedPublicKeyCallback = func(meta ssh.ConnMetadata, key ssh.PublicKey, _ *ssh.Permissions, _ string) (*ssh.Permissions, error) {
			a, err := s.lookupKey(ctx, meta.User(), key)
			if err != nil {
				return nil, errLogin
			}
			return finish(a)
		}
	}
	if cfg.KeyboardInteractive {
		opts.KeyboardInteractiveCallback = func(meta ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			if s.auth.RateLimit(ctx, "remote:"+ip, 120) != nil {
				return nil, errLogin
			}
			password, err := challengeOne(challenge, "Password: ")
			if err != nil {
				return nil, errLogin
			}
			login, err := ParseLogin(meta.User())
			if err != nil || s.auth.RateLimit(ctx, "ssh-password:"+login.Username, 30) != nil {
				return nil, errLogin
			}
			account, err := s.auth.SSHPassword(ctx, login.Username, password)
			if err != nil {
				return nil, errLogin
			}
			if account.HasTOTP {
				if s.auth.RateLimit(ctx, "ssh-otp:"+account.Username, 15) != nil {
					return nil, errLogin
				}
				code, err := challengeOne(challenge, "Verification code: ")
				if err != nil || s.auth.SSHVerifyOTP(ctx, account, code) != nil {
					return nil, errLogin
				}
			}
			return finish(identity{SSHAccount: account, login: login, method: "keyboard-interactive"})
		}
	}
	return opts
}
