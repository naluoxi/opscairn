package sshgate

import (
	"bytes"
	"context"
	"crypto/rsa"
	"database/sql"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

var (
	errLogin       = errors.New("SSH authentication failed")
	errKeyRejected = errors.New("no matching SSH public key")
)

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

// A handshake can try multiple keys and credentials. Finalize at most one
// failure after NewServerConn returns, and none if any method succeeded.
type authentication struct {
	identity
	failure, candidate, auditCode string
	rejectedKey, otherAttempt     bool
}

func (a *authentication) refuse(err error) (*ssh.Permissions, error) {
	switch {
	case errors.Is(err, auth.ErrSSHUnknownUser):
		a.failure = "invalid_user"
	case errors.Is(err, auth.ErrInvalidCredentials):
		a.failure = "password"
	case errors.Is(err, auth.ErrSSHInvalidOTP):
		a.failure = "otp"
	case errors.Is(err, auth.ErrRateLimited):
		a.auditCode = "rate_limited"
	case errors.Is(err, auth.ErrFactor), errors.Is(err, errLogin), errors.Is(err, errKeyRejected):
		a.auditCode = "authentication_failed"
	default:
		a.auditCode = "storage_error"
	}
	return nil, errLogin
}

func (a *authentication) denial(err error) (failure, code string) {
	switch {
	case a.ID > 0:
		return "", "connection_failed"
	case a.failure != "":
		return a.failure, "authentication_failed"
	case a.candidate != "" && errors.Is(err, rsa.ErrVerification):
		return a.candidate, "authentication_failed"
	case a.rejectedKey && !a.otherAttempt:
		return "key_rejected", "authentication_failed"
	case a.auditCode != "":
		return "", a.auditCode
	case errors.Is(err, errProxyHeader):
		return "", "protocol_error"
	default:
		return "", "connection_failed"
	}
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
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return identity{}, err
	}
	if err != nil || !bytes.Equal(wire, key.Marshal()) {
		return identity{}, errKeyRejected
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

func (s *Service) handshake(ctx context.Context, cfg Config, signer ssh.Signer, ip string, attempt *authentication) *ssh.ServerConfig {
	opts := &ssh.ServerConfig{MaxAuthTries: 5, ServerVersion: "SSH-2.0-OpsCairn",
		PublicKeyAuthAlgorithms: ssh.SupportedAlgorithms().PublicKeyAuths,
	}
	opts.AddHostKey(signer)
	finish := func(a identity) (*ssh.Permissions, error) {
		if a.ID <= 0 {
			return nil, errLogin
		}
		attempt.identity = a
		return &ssh.Permissions{}, nil
	}
	if cfg.PublicKeyAuth {
		opts.PublicKeyCallback = func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			attempt.candidate = "publickey"
			if _, ok := key.(*ssh.Certificate); ok {
				attempt.candidate = "certificate"
			}
			// Agents can offer several unsigned keys before signing. Only
			// count a connection made up entirely of unmatched plain keys.
			_, err := s.lookupKey(ctx, meta.User(), key)
			if errors.Is(err, errKeyRejected) {
				attempt.rejectedKey = true
			} else {
				// Even a cancelled signature, a certificate probe or a
				// failed lookup rules this out for the rest of the handshake.
				attempt.otherAttempt = true
			}
			if err != nil {
				return attempt.refuse(err)
			}
			return &ssh.Permissions{}, nil
		}
		opts.VerifiedPublicKeyCallback = func(meta ssh.ConnMetadata, key ssh.PublicKey, _ *ssh.Permissions, _ string) (*ssh.Permissions, error) {
			a, err := s.lookupKey(ctx, meta.User(), key)
			if err != nil {
				// Account, key or certificate may have changed since the offer.
				return attempt.refuse(err)
			}
			return finish(a)
		}
	}
	if cfg.KeyboardInteractive {
		opts.KeyboardInteractiveCallback = func(meta ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			attempt.otherAttempt = true
			if err := s.auth.RateLimit(ctx, "ssh-interactive:"+ip, 120); err != nil {
				return attempt.refuse(err)
			}
			password, err := challengeOne(challenge, "Password: ")
			if err != nil {
				return nil, errLogin
			}
			login, err := ParseLogin(meta.User())
			if err != nil {
				return attempt.refuse(auth.ErrSSHUnknownUser)
			}
			if err := s.auth.RateLimit(ctx, "ssh-password:"+login.Username, 30); err != nil {
				return attempt.refuse(err)
			}
			account, err := s.auth.SSHPassword(ctx, login.Username, password)
			if err != nil {
				return attempt.refuse(err)
			}
			if account.HasTOTP {
				if err := s.auth.RateLimit(ctx, "ssh-otp:"+account.Username, 15); err != nil {
					return attempt.refuse(err)
				}
				code, err := challengeOne(challenge, "Verification code: ")
				if err != nil {
					return nil, errLogin
				}
				if err := s.auth.SSHVerifyOTP(ctx, account, code); err != nil {
					return attempt.refuse(err)
				}
			}
			return finish(identity{SSHAccount: account, login: login, method: "keyboard-interactive"})
		}
	}
	return opts
}
