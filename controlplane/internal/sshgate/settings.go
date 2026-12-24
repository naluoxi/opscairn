package sshgate

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"golang.org/x/crypto/ssh"
)

type Config struct {
	Version               string `json:"version"`
	Enabled               bool   `json:"enabled"`
	ListenIP              string `json:"listen_ip"`
	ListenPort            int    `json:"listen_port"`
	PublicHost            string `json:"public_host"`
	PublicPort            int    `json:"public_port"`
	PublicKeyAuth         bool   `json:"public_key_auth"`
	KeyboardInteractive   bool   `json:"keyboard_interactive"`
	AllowExternalListen   bool   `json:"allow_external_listen"`
	IdleMinutes           int    `json:"idle_minutes"`
	MaxConnectionsPerUser int    `json:"max_connections_per_user"`
}

type Settings struct {
	Config
	HostKey     string `json:"host_key"`
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
	ErrorCode   string `json:"error_code,omitempty"`
}

type storedSettings struct {
	Config
	encrypted []byte
}

const hostKeyID = "ssh-gateway-host-ed25519-v1"

var dnsLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func validHost(name string) bool {
	if a, err := netip.ParseAddr(name); err == nil {
		return a.Zone() == "" && !a.Is4In6() && (a.IsLoopback() || a.IsGlobalUnicast())
	}
	if len(name) == 0 || len(name) > 253 || strings.Trim(name, "0123456789.") == "" {
		return false
	}
	for _, part := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if !dnsLabel.MatchString(part) {
			return false
		}
	}
	return true
}

func (c Config) valid() bool {
	a, err := netip.ParseAddr(c.ListenIP)
	return err == nil && a.Zone() == "" && !a.Is4In6() && (a.IsLoopback() || a.IsGlobalUnicast() || a.IsUnspecified()) &&
		(!c.Enabled && c.PublicHost == "" || validHost(c.PublicHost)) && c.ListenPort >= 1 && c.ListenPort <= 65535 &&
		c.PublicPort >= 1 && c.PublicPort <= 65535 && (c.PublicKeyAuth || c.KeyboardInteractive) &&
		c.IdleMinutes >= 1 && c.IdleMinutes <= 1440 && c.MaxConnectionsPerUser >= 1 && c.MaxConnectionsPerUser <= 100
}

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readSettings(ctx context.Context, q rowQuery) (storedSettings, error) {
	return readServer(ctx, q, false)
}

func readServer(ctx context.Context, q rowQuery, lock bool) (storedSettings, error) {
	var v storedSettings
	query := `SELECT version::text,enabled,host(listen_ip),listen_port,public_host,public_port,
 public_key_auth,keyboard_interactive,allow_external_listen,idle_minutes,max_connections_per_user,host_key
 FROM ssh_gateway_server WHERE singleton`
	if lock {
		query += " FOR SHARE"
	}
	err := q.QueryRowContext(ctx, query).Scan(&v.Version, &v.Enabled, &v.ListenIP, &v.ListenPort, &v.PublicHost, &v.PublicPort,
		&v.PublicKeyAuth, &v.KeyboardInteractive, &v.AllowExternalListen, &v.IdleMinutes, &v.MaxConnectionsPerUser, &v.encrypted)
	return v, err
}

func (s *Service) hostKey(v storedSettings) (ssh.Signer, error) {
	if s.runtime == nil || s.runtime.vault == nil || len(v.encrypted) == 0 {
		return nil, credential.ErrUnavailable
	}
	seed, err := s.runtime.vault.Open(hostKeyID, v.encrypted)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	if len(seed) != ed25519.SeedSize {
		return nil, credential.ErrUnavailable
	}
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
}

func (s *Service) status(v storedSettings) Settings {
	out := Settings{Config: v.Config, State: "disabled"}
	if v.Enabled {
		out.State = "pending"
		if r := s.runtime; r != nil {
			r.mu.Lock()
			if r.version == v.Version {
				out.State, out.ErrorCode = r.state, r.failure
			}
			r.mu.Unlock()
		}
	}
	if len(v.encrypted) > 0 {
		if signer, err := s.hostKey(v); err == nil {
			out.HostKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
			out.Fingerprint = ssh.FingerprintSHA256(signer.PublicKey())
		} else {
			out.State, out.ErrorCode = "error", "key_unavailable"
		}
	}
	return out
}

func (s *Service) Settings(ctx context.Context, actor *auth.User) (Settings, error) {
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	v, err := readSettings(ctx, tx)
	if err != nil {
		return Settings{}, err
	}
	return s.status(v), nil
}

func (s *Service) Save(ctx context.Context, actor *auth.User, session string, cfg Config, rotate bool, ticket string) (Settings, error) {
	if s.runtime == nil {
		return Settings{}, credential.ErrUnavailable
	}
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	current, err := readSettings(ctx, tx)
	if err != nil {
		return Settings{}, err
	}
	if cfg.Version != current.Version {
		return Settings{}, ErrConflict
	}
	action := "ssh_gateway.server.update"
	if rotate {
		action = "ssh_gateway.host_key.rotate"
		cfg = current.Config
	}
	if !cfg.valid() {
		return Settings{}, ErrInvalid
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return Settings{}, err
	}
	scope := auth.SSHServerScope(session, string(data), rotate)
	if err = s.auth.VerifySessionTicket(ctx, tx, actor.ID, session, scope, ticket); err != nil {
		return Settings{}, err
	}
	next := storedSettings{Config: cfg, encrypted: current.encrypted}
	if rotate || len(next.encrypted) == 0 {
		if s.runtime.vault == nil {
			return Settings{}, credential.ErrUnavailable
		}
		_, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			return Settings{}, err
		}
		defer clear(key)
		seed := key.Seed()
		next.encrypted = s.runtime.vault.Seal(hostKeyID, seed)
		clear(seed)
	}
	if cfg.Enabled {
		if _, err := s.hostKey(next); err != nil {
			return Settings{}, err
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE ssh_gateway_server SET version=gen_random_uuid(),enabled=$1,listen_ip=$2,listen_port=$3,public_host=$4,
 public_port=$5,public_key_auth=$6,keyboard_interactive=$7,idle_minutes=$8,max_connections_per_user=$9,host_key=$10,allow_external_listen=$12
 WHERE version=$11 RETURNING version::text`, cfg.Enabled, cfg.ListenIP, cfg.ListenPort, cfg.PublicHost, cfg.PublicPort, cfg.PublicKeyAuth, cfg.KeyboardInteractive,
		cfg.IdleMinutes, cfg.MaxConnectionsPerUser, next.encrypted, current.Version, cfg.AllowExternalListen).Scan(&next.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return Settings{}, ErrConflict
	}
	if err != nil {
		return Settings{}, err
	}
	detail := auth.UserAudit(actor.ID, "succeeded", string(data))
	detail.ResourceType = "system_setting"
	detail.ResourceName = "SSH"
	detail.PreviousPublicFingerprint = s.status(current).Fingerprint
	detail.PublicFingerprint = s.status(next).Fingerprint
	if err = s.auth.AuditEventInTx(ctx, tx, actor.Username, action, "ssh", detail); err != nil {
		return Settings{}, err
	}
	if err = tx.Commit(); err != nil {
		return Settings{}, err
	}
	applyCtx, cancel := context.WithTimeout(s.runtime.ctx, 5*time.Second)
	defer cancel()
	s.reconcile(applyCtx)
	return s.status(next), nil
}

type Endpoint struct {
	AllowExternalListen bool   `json:"allow_external_listen"`
	Enabled             bool   `json:"enabled"`
	PublicHost          string `json:"public_host"`
	PublicPort          int    `json:"public_port"`
	HostKey             string `json:"host_key"`
	Fingerprint         string `json:"fingerprint"`
}

func (s *Service) Endpoint(ctx context.Context, actor *auth.User) (Endpoint, error) {
	v, err := s.accountSettings(ctx, actor)
	if err != nil {
		return Endpoint{}, err
	}
	return s.endpoint(v), nil
}

func (s *Service) accountSettings(ctx context.Context, actor *auth.User) (storedSettings, error) {
	if actor == nil || actor.ID <= 0 {
		return storedSettings{}, authz.ErrDenied
	}
	var allowed bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM users WHERE id=$1 AND enabled AND ssh_access_enabled AND removed_at IS NULL)`, actor.ID).Scan(&allowed)
	if err != nil || !allowed {
		return storedSettings{}, err
	}
	return readSettings(ctx, s.db)
}

func (s *Service) endpoint(v storedSettings) Endpoint {
	status := s.status(v)
	if status.State != "listening" || !v.Enabled || status.HostKey == "" {
		return Endpoint{}
	}
	return Endpoint{Enabled: true, PublicHost: v.PublicHost, PublicPort: v.PublicPort, HostKey: status.HostKey, Fingerprint: status.Fingerprint, AllowExternalListen: v.AllowExternalListen}
}
