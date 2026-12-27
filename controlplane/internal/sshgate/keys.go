package sshgate

import (
	"context"
	"crypto/rsa"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

var (
	ErrInvalid  = errors.New("invalid SSH gateway parameters")
	ErrConflict = errors.New("SSH gateway configuration changed or duplicate key")
)

type Service struct {
	db         *sql.DB
	ids        *idgen.Generator
	auth       *auth.Service
	access     *authz.Service
	runtime    *runtime
	protection loginProtection
}

func New(db *sql.DB, ids *idgen.Generator, accounts *auth.Service, access *authz.Service) *Service {
	return &Service{db: db, ids: ids, auth: accounts, access: access}
}

type Key struct {
	ID          idgen.ID   `json:"id"`
	Name        string     `json:"name"`
	Algorithm   string     `json:"algorithm"`
	Fingerprint string     `json:"fingerprint"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
}

// Parse a single public key, never an authorized_keys policy, certificate
// or private key. Discard the comment before storing the binary body.
func parseKey(line string) (ssh.PublicKey, error) {
	line = strings.TrimSpace(line)
	if len(line) > 16384 || strings.ContainsAny(line, "\r\n\x00") {
		return nil, ErrInvalid
	}
	key, _, opts, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || len(opts) != 0 || len(rest) != 0 || len(key.Marshal()) > 8192 {
		return nil, ErrInvalid
	}
	switch key.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
	case ssh.KeyAlgoRSA:
		pub, ok := key.(ssh.CryptoPublicKey)
		if !ok {
			return nil, ErrInvalid
		}
		r, ok := pub.CryptoPublicKey().(*rsa.PublicKey)
		if !ok || r.N.BitLen() < 2048 || r.N.BitLen() > 8192 {
			return nil, ErrInvalid
		}
	default:
		return nil, ErrInvalid
	}
	if strings.Fields(line)[0] != key.Type() {
		return nil, ErrInvalid
	}
	return key, nil
}

func (s *Service) Keys(ctx context.Context, actor *auth.User) ([]Key, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,algorithm,fingerprint,created_at,last_used_at FROM ssh_gateway_keys
 WHERE user_id=$1 ORDER BY created_at DESC,id DESC`, actor.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Key{}
	for rows.Next() {
		var k Key
		if err := rows.Scan(&k.ID, &k.Name, &k.Algorithm, &k.Fingerprint, &k.CreatedAt, &k.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Service) AddKey(ctx context.Context, actor *auth.User, session, name, line, ticket string) (Key, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return Key{}, ErrInvalid
	}
	pub, err := parseKey(line)
	if err != nil {
		return Key{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Key{}, err
	}
	defer tx.Rollback()
	k := Key{Name: name, Fingerprint: ssh.FingerprintSHA256(pub), Algorithm: pub.Type()}
	scope := auth.SSHKeyScope(session, name, k.Fingerprint)
	if err = s.auth.VerifySessionTicket(ctx, tx, actor.ID, session, scope, ticket); err != nil {
		return Key{}, err
	}
	k.ID = s.ids.NewID()
	err = tx.QueryRowContext(ctx, `INSERT INTO ssh_gateway_keys(id,user_id,name,algorithm,fingerprint,public_key)
 SELECT $1,$2,$3,$4,$5,$6 WHERE (SELECT count(*) FROM ssh_gateway_keys WHERE user_id=$2)<64
 AND NOT EXISTS(SELECT 1 FROM ssh_gateway_certificates WHERE user_id=$2 AND fingerprint=$5) RETURNING created_at`, k.ID, actor.ID, k.Name, k.Algorithm, k.Fingerprint, pub.Marshal()).Scan(&k.CreatedAt)
	if err != nil {
		var pg *pgconn.PgError
		if errors.Is(err, sql.ErrNoRows) || errors.As(err, &pg) && pg.Code == "23505" {
			return Key{}, ErrConflict
		}
		return Key{}, err
	}
	if err = s.keyAudit(ctx, tx, actor, k, "ssh_gateway.key.add"); err != nil {
		return Key{}, err
	}
	return k, tx.Commit()
}

func (s *Service) RevokeKey(ctx context.Context, actor *auth.User, session string, id idgen.ID, ticket string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.auth.VerifySessionTicket(ctx, tx, actor.ID, session, auth.SSHKeyRevokeScope(session, id), ticket); err != nil {
		return err
	}
	k := Key{ID: id}
	err = tx.QueryRowContext(ctx, `DELETE FROM ssh_gateway_keys WHERE id=$1 AND user_id=$2 RETURNING name,fingerprint`, id, actor.ID).Scan(&k.Name, &k.Fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.ErrDenied
	}
	if err != nil {
		return err
	}
	if err = s.keyAudit(ctx, tx, actor, k, "ssh_gateway.key.revoke"); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if s.runtime != nil {
		s.runtime.live.Range(func(_, value any) bool {
			if p := value.(*peer); p.keyID == id {
				p.close("key_revoked")
			}
			return true
		})
	}
	return nil
}

func (s *Service) keyAudit(ctx context.Context, tx *sql.Tx, actor *auth.User, k Key, action string) error {
	return s.auth.AuditEventInTx(ctx, tx, actor.Username, action, fmt.Sprint(k.ID), auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "credential", ResourceName: k.Name, PublicFingerprint: k.Fingerprint,
	})
}
