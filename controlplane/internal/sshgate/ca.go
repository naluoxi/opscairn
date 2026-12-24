package sshgate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"golang.org/x/crypto/ssh"
)

const userCAKeyID = "ssh-gateway-user-ca-ed25519-v1"

type CAConfig struct {
	Version        string `json:"version"`
	Enabled        bool   `json:"enabled"`
	DefaultMinutes int    `json:"default_minutes"`
	MaxMinutes     int    `json:"max_minutes"`
}

type CASettings struct {
	CAConfig
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key"`
}

type storedCA struct {
	CAConfig
	encrypted, public []byte
}

func readCA(ctx context.Context, q rowQuery, lock bool) (storedCA, error) {
	query := `SELECT version::text,enabled,default_minutes,max_minutes,private_seed,public_key FROM ssh_gateway_ca WHERE singleton`
	if lock {
		// Serialize issuance with rotation and disable, including across Panels.
		query += " FOR SHARE"
	}
	var c storedCA
	err := q.QueryRowContext(ctx, query).Scan(&c.Version, &c.Enabled, &c.DefaultMinutes, &c.MaxMinutes, &c.encrypted, &c.public)
	return c, err
}

func (c storedCA) settings() CASettings {
	out := CASettings{CAConfig: c.CAConfig}
	if key, err := ssh.ParsePublicKey(c.public); err == nil {
		out.Fingerprint = ssh.FingerprintSHA256(key)
		out.PublicKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	}
	return out
}

func (s *Service) caSigner(c storedCA) (ssh.Signer, error) {
	if s.runtime == nil || s.runtime.vault == nil || len(c.encrypted) == 0 {
		return nil, credential.ErrUnavailable
	}
	seed, err := s.runtime.vault.Open(userCAKeyID, c.encrypted)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	if len(seed) != ed25519.SeedSize {
		return nil, credential.ErrUnavailable
	}
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil || !bytes.Equal(signer.PublicKey().Marshal(), c.public) {
		return nil, credential.ErrUnavailable
	}
	return signer, nil
}

func (s *Service) CASettings(ctx context.Context, actor *auth.User) (CASettings, error) {
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return CASettings{}, err
	}
	defer tx.Rollback()
	c, err := readCA(ctx, tx, false)
	if err != nil {
		return CASettings{}, err
	}
	return c.settings(), nil
}

func (s *Service) SaveCA(ctx context.Context, actor *auth.User, session string, cfg CAConfig, rotate bool, ticket string) (CASettings, error) {
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return CASettings{}, err
	}
	defer tx.Rollback()
	current, err := readCA(ctx, tx, false)
	if err != nil {
		return CASettings{}, err
	}
	if cfg.Version != current.Version {
		return CASettings{}, ErrConflict
	}
	action := "ssh_gateway.ca.update"
	if rotate {
		action = "ssh_gateway.ca.rotate"
		cfg = current.CAConfig
	}
	if cfg.DefaultMinutes < 1 || cfg.DefaultMinutes > cfg.MaxMinutes || cfg.MaxMinutes > 1440 {
		return CASettings{}, ErrInvalid
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return CASettings{}, err
	}
	scope := auth.SSHCertificateScope(session, string(data), rotate)
	if err = s.auth.VerifySessionTicket(ctx, tx, actor.ID, session, scope, ticket); err != nil {
		return CASettings{}, err
	}
	next := current
	next.CAConfig = cfg
	if rotate || (cfg.Enabled && len(current.encrypted) == 0) {
		if s.runtime == nil || s.runtime.vault == nil {
			return CASettings{}, credential.ErrUnavailable
		}
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return CASettings{}, err
		}
		defer clear(key)
		seed := key.Seed()
		next.encrypted = s.runtime.vault.Seal(userCAKeyID, seed)
		clear(seed)
		wire, err := ssh.NewPublicKey(pub)
		if err != nil {
			return CASettings{}, err
		}
		next.public = wire.Marshal()
	}
	if cfg.Enabled {
		if _, err := s.caSigner(next); err != nil {
			return CASettings{}, err
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE ssh_gateway_ca SET version=gen_random_uuid(),enabled=$1,default_minutes=$2,
 max_minutes=$3,private_seed=$4,public_key=$5 WHERE version=$6 RETURNING version::text`,
		cfg.Enabled, cfg.DefaultMinutes, cfg.MaxMinutes, next.encrypted, next.public, cfg.Version).Scan(&next.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return CASettings{}, ErrConflict
	}
	if err != nil {
		return CASettings{}, err
	}
	var closed []string
	if rotate || (current.Enabled && !cfg.Enabled) {
		if _, err = tx.ExecContext(ctx, `UPDATE ssh_gateway_certificates SET revoked_at=clock_timestamp()
 WHERE revoked_at IS NULL AND expires_at>clock_timestamp()`); err != nil {
			return CASettings{}, err
		}
		closed, err = deleteCertificateSessions(ctx, tx, 0)
		if err != nil {
			return CASettings{}, err
		}
	}
	out := next.settings()
	detail := auth.UserAudit(actor.ID, "succeeded", string(data))
	detail.ResourceType = "system_setting"
	detail.ResourceName = "SSH user CA"
	detail.PreviousPublicFingerprint = current.settings().Fingerprint
	detail.PublicFingerprint = out.Fingerprint
	if err = s.auth.AuditEventInTx(ctx, tx, actor.Username, action, "ssh", detail); err != nil {
		return CASettings{}, err
	}
	if err = tx.Commit(); err != nil {
		return CASettings{}, err
	}
	s.closeCertificateSessions(closed)
	return out, nil
}
