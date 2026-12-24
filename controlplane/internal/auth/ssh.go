package auth

import (
	"context"
	"database/sql"
	"errors"

	"golang.org/x/crypto/bcrypt"
)

// SSHAccount is a snapshot used during a single SSH handshake. It has no
// browser session. Admission and the live connection recheck Version.
type SSHAccount struct {
	User
	Version int64
	HasTOTP bool
}

func (s *Service) SSHPassword(ctx context.Context, username, password string) (SSHAccount, error) {
	var a SSHAccount
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT id,username,role,enabled,security_version,coalesce(octet_length(totp_secret),0)>0,password_hash
 FROM users WHERE username=$1 AND enabled AND ssh_access_enabled AND removed_at IS NULL`, username).Scan(&a.ID, &a.Username, &a.Role, &a.Enabled, &a.Version, &a.HasTOTP, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return SSHAccount{}, ErrInvalidCredentials
	}
	if err != nil {
		return SSHAccount{}, err
	}
	if len(password) == 0 || len(password) > 72 || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return SSHAccount{}, ErrInvalidCredentials
	}
	return a, nil
}

func (s *Service) SSHVerifyOTP(ctx context.Context, a SSHAccount, code string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := s.loadAccount(ctx, tx, a.ID)
	if err != nil {
		return err
	}
	if a.Version != u.Version || a.Username != u.Username || !a.HasTOTP {
		return ErrFactor
	}
	if err = s.verifyOTP(ctx, tx, u, code); err != nil {
		return err
	}
	return tx.Commit()
}

func SSHServerScope(session, config string, rotate bool) StepUpScope {
	if rotate {
		return actionScope("ssh_gateway.host_key.rotate", session, config)
	}
	return actionScope("ssh_gateway.server.update", session, config)
}

func SSHCertificateScope(session, config string, rotate bool) StepUpScope {
	if rotate {
		return actionScope("ssh_gateway.ca.rotate", session, config)
	}
	return actionScope("ssh_gateway.ca.update", session, config)
}
